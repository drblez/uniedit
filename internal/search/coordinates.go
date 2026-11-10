package search

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// Coordinates переводит логические stored offsets версии в DocPosition.
// Position получает ctx и нулевой raw offset. UnitAt получает raw offset единицы
// и байты проекции text, начинающиеся с неё; final означает, что конец text —
// конец данных. Возвращает длину единицы в проекции size и её исходную ширину
// width; size == 0 (только при !final) — нужно дочитать text. Единицей служит и
// недопустимая единица исходных байтов, поэтому ширину нельзя вывести из rune.
// Методы не читают весь префикс повторно.
type Coordinates interface {
	Position(ctx context.Context, raw uint64) (document.DocPosition, error)
	UnitAt(ctx context.Context, raw uint64, text []byte, final bool) (size int, width uint64, err error)
}

// FileCoordinates адресует один SourceRoot, где текст — piece 1 без BOM.
type FileCoordinates struct {
	// RootID закреплён SourceVersion, Format задаёт strict кодировку, Size включает BOM.
	RootID document.RootID
	Format document.Format
	Size   uint64
}

// Position переводит raw файловый offset в source piece, исключая preamble.
// ctx задаёт отмену; возвращает координату либо ошибку формата/границ.
func (c FileCoordinates) Position(ctx context.Context, raw uint64) (document.DocPosition, error) {
	if ctx == nil || c.RootID == 0 {
		return document.DocPosition{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return document.DocPosition{}, err
	}
	preamble, err := source.Preamble(c.Format)
	if err != nil || raw < uint64(len(preamble)) || raw > c.Size {
		return document.DocPosition{}, ErrInvalid
	}
	return document.DocPosition{RootID: c.RootID, PieceID: 1, Offset: raw - uint64(len(preamble))}, nil
}

// UnitAt возвращает первую единицу проекции text по кодировке файла и проверяет
// попадание её исходной ширины в тот же файловый диапазон raw..Size. ctx задаёт
// отмену; ошибочный offset или байты, не являющиеся проекцией, отвергаются.
func (c FileCoordinates) UnitAt(ctx context.Context, raw uint64, text []byte, final bool) (int, uint64, error) {
	if _, err := c.Position(ctx, raw); err != nil {
		return 0, 0, err
	}
	size, width, err := source.NextUnit(c.Format.Encoding, text, final)
	if err != nil || width > c.Size-raw {
		return 0, 0, ErrInvalid
	}
	return size, width, nil
}

// RootCoordinates заимствует immutable Root и кэширует один исходный piece.
// Один экземпляр используется последовательно в одной операции поиска.
type RootCoordinates struct {
	// Root — закреплённый снимок, не изменяемый текущий root Editor.
	Root *document.Root
	// start/end/encoding удерживают только текущий piece, не таблицу всех символов.
	start, end uint64
	encoding   document.Encoding
}

// Position возвращает каноническую raw координату root за O(log pieces).
// ctx управляет metadata I/O; возвращает ошибку отсутствующего root/дерева/границ.
func (c *RootCoordinates) Position(ctx context.Context, raw uint64) (document.DocPosition, error) {
	if c == nil || c.Root == nil {
		return document.DocPosition{}, ErrInvalid
	}
	return c.Root.PositionAtStoredOffset(ctx, raw)
}

// UnitAt получает первую единицу проекции text по кодировке оригинального piece,
// включая root из разных кодировок. ctx задаёт отмену, raw — глобальный stored
// offset, text и final — как в Coordinates. Возвращает длину и ширину единицы
// либо ошибку границы/версии/кодировки.
func (c *RootCoordinates) UnitAt(ctx context.Context, raw uint64, text []byte, final bool) (int, uint64, error) {
	if ctx == nil || c == nil || c.Root == nil {
		return 0, 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if c.encoding == "" || raw < c.start || raw >= c.end {
		position, err := c.Root.PositionAtStoredOffset(ctx, raw)
		if err != nil {
			return 0, 0, err
		}
		piece, err := c.Root.PieceAt(ctx, position)
		if err != nil {
			return 0, 0, err
		}
		if position.Offset == piece.Length && raw < c.Root.Stats().StoredBytes {
			position.PieceID++
			position.Offset = 0
			piece, err = c.Root.PieceAt(ctx, position)
			if err != nil {
				return 0, 0, err
			}
		}
		c.start, c.end = raw-position.Offset, raw-position.Offset+piece.Length
		c.encoding = piece.Encoding
	}
	size, width, err := source.NextUnit(c.encoding, text, final)
	if err != nil || raw >= c.end {
		return 0, 0, ErrInvalid
	}
	// В UTF-8 проекция совпадает с исходными байтами: корректная
	// последовательность из байтов соседних pieces (после удаления байта между
	// ними) — одна единица шириной size, поэтому конец piece не проверяется.
	if c.encoding != document.UTF8 && width > c.end-raw {
		return 0, 0, ErrInvalid
	}
	return size, width, nil
}

// coordinateCursor продвигается только вперёд по UTF-8 строки; независимые
// start/end cursors сохраняют O(n) даже для перекрывающихся буквальных совпадений.
type coordinateCursor struct {
	// line/coordinates задают одну версию, utf8Offset/raw/runes — текущую позицию.
	line        PreparedLine
	coordinates Coordinates
	utf8Offset  uint64
	raw         uint64
	runes       uint64
	// unitStart — начало последней пройденной единицы: конец, привязанный к концу
	// единицы, может оказаться дальше следующего target внутри той же единицы.
	unitStart uint64
	// buffer/used удерживают текущую UTF-8 порцию, не prefix всей строки.
	buffer []byte
	used   int
}

// advance достигает target на границе единицы проекции. Граница regexp-совпадения
// может попасть внутрь тройки UTF-16: regexp видит её как три отдельных
// недопустимых байта. Поэтому target внутри единицы привязывается к её началу
// при down и к её концу иначе. Возвращает привязанный UTF-8 offset строки, raw
// offset и колонку в шагах utf8.DecodeRune: недопустимый байт — один шаг,
// тройка — три.
func (c *coordinateCursor) advance(ctx context.Context, target uint64, down bool) (uint64, uint64, uint64, error) {
	if target > c.line.Bytes || target < c.utf8Offset && (down || target <= c.unitStart) {
		return 0, 0, 0, ErrInvalid
	}
	for c.utf8Offset < target {
		if err := ctx.Err(); err != nil {
			return 0, 0, 0, err
		}
		size, width := 0, uint64(0)
		if c.used < len(c.buffer) {
			final := c.utf8Offset+uint64(len(c.buffer)-c.used) == c.line.Bytes
			var err error
			size, width, err = c.coordinates.UnitAt(ctx, c.raw, c.buffer[c.used:], final)
			if err != nil {
				return 0, 0, 0, err
			}
		}
		if size == 0 {
			length := min(uint64(lineBufferBytes), c.line.Bytes-c.utf8Offset)
			if cap(c.buffer) < int(length) {
				c.buffer = make([]byte, int(length))
			} else {
				c.buffer = c.buffer[:length]
			}
			n, err := c.line.ReadAt(ctx, c.buffer, c.utf8Offset)
			if err != nil && !errors.Is(err, io.EOF) || n != len(c.buffer) {
				return 0, 0, 0, errors.Join(err, io.ErrUnexpectedEOF)
			}
			c.used = 0
			continue
		}
		if down && uint64(size) > target-c.utf8Offset {
			break
		}
		for unit := c.buffer[c.used : c.used+size]; len(unit) > 0; c.runes++ {
			_, n := utf8.DecodeRune(unit)
			unit = unit[n:]
		}
		var err error
		c.raw, err = document.Add64(c.raw, width)
		if err != nil {
			return 0, 0, 0, err
		}
		c.unitStart = c.utf8Offset
		c.utf8Offset += uint64(size)
		c.used += size
	}
	return c.utf8Offset, c.raw, c.runes, nil
}

// MappedMatch сохраняет точные версии и обе известные системы координат.
type MappedMatch struct {
	// Revision/Range адресуют одну исходную immutable версию.
	Revision document.Revision
	Range    document.DocRange
	// RawStart/End — logical stored bytes; UTF8Start/End — глобальные decoded bytes.
	RawStart, RawEnd   uint64
	UTF8Start, UTF8End uint64
	// RuneColumn — нулевая колонка начала совпадения в кодовых точках исходной строки.
	RuneColumn uint64
}

// LineMapper переводит упорядоченные matches одной строки без повторного сканирования
// старого префикса. Вызывающий использует один экземпляр последовательно.
type LineMapper struct {
	// line/coordinates/revision закреплены до завершения синхронного line callback.
	line        PreparedLine
	coordinates Coordinates
	revision    document.Revision
	// start/end независимо поддерживают перекрытия без обратной перемотки.
	start, end coordinateCursor
}

// NewLineMapper привязывает line, coordinates и ненулевую revision без I/O.
// Возвращает mapper либо ошибку входа; line остаётся заимствованной до конца обработки.
func NewLineMapper(line PreparedLine, coordinates Coordinates, revision document.Revision) (*LineMapper, error) {
	if coordinates == nil || revision == 0 {
		return nil, ErrInvalid
	}
	return &LineMapper{line: line, coordinates: coordinates, revision: revision, start: coordinateCursor{line: line, coordinates: coordinates, raw: line.RawStart}, end: coordinateCursor{line: line, coordinates: coordinates, raw: line.RawStart}}, nil
}

// Map переводит match относительно строки в точный MappedMatch той же версии.
// ctx задаёт отмену; начала и концы должны быть монотонными. Начало внутри
// единицы проекции привязывается к её началу, конец — к её концу; UTF8Start/End
// результата отражают привязанные границы.
// Возвращает ошибку кодировки/дерева/границ; документы и представления не меняются.
func (m *LineMapper) Map(ctx context.Context, match Match) (MappedMatch, error) {
	if m == nil || ctx == nil || match.Start > match.End {
		return MappedMatch{}, ErrInvalid
	}
	startOffset, start, column, err := m.start.advance(ctx, match.Start, true)
	if err != nil {
		return MappedMatch{}, err
	}
	endOffset, end, _, err := m.end.advance(ctx, match.End, false)
	if err != nil {
		return MappedMatch{}, err
	}
	a, err := m.coordinates.Position(ctx, start)
	if err != nil {
		return MappedMatch{}, err
	}
	b, err := m.coordinates.Position(ctx, end)
	if err != nil {
		return MappedMatch{}, err
	}
	utf8Start, err := document.Add64(m.line.UTF8Start, startOffset)
	if err != nil {
		return MappedMatch{}, err
	}
	utf8End, err := document.Add64(m.line.UTF8Start, endOffset)
	if err != nil {
		return MappedMatch{}, err
	}
	return MappedMatch{Revision: m.revision, Range: document.DocRange{Start: a, End: b}, RawStart: start, RawEnd: end, UTF8Start: utf8Start, UTF8End: utf8End, RuneColumn: column}, nil
}
