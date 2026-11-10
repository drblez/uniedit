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
// Position получает ctx и нулевой raw offset; RuneBytes возвращает исходную
// encoded ширину rune по этому offset. Методы не читают весь префикс повторно.
type Coordinates interface {
	Position(ctx context.Context, raw uint64) (document.DocPosition, error)
	RuneBytes(ctx context.Context, raw uint64, value rune) (uint64, error)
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

// RuneBytes возвращает encoded ширину value и проверяет попадание в тот же
// файловый диапазон raw..Size. ctx задаёт отмену; ошибочный scalar/offset отвергается.
func (c FileCoordinates) RuneBytes(ctx context.Context, raw uint64, value rune) (uint64, error) {
	if _, err := c.Position(ctx, raw); err != nil {
		return 0, err
	}
	width, err := source.EncodedRuneBytes(c.Format.Encoding, value)
	if err != nil || width > c.Size-raw {
		return 0, ErrInvalid
	}
	return width, nil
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

// RuneBytes получает encoded ширину по оригинальному piece, включая root из
// разных кодировок. ctx задаёт отмену, raw — глобальный stored offset, value —
// декодированная точка. Возвращает ширину либо ошибку границы/версии/кодировки.
func (c *RootCoordinates) RuneBytes(ctx context.Context, raw uint64, value rune) (uint64, error) {
	if ctx == nil || c == nil || c.Root == nil {
		return 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if c.encoding == "" || raw < c.start || raw >= c.end {
		position, err := c.Root.PositionAtStoredOffset(ctx, raw)
		if err != nil {
			return 0, err
		}
		piece, err := c.Root.PieceAt(ctx, position)
		if err != nil {
			return 0, err
		}
		if position.Offset == piece.Length && raw < c.Root.Stats().StoredBytes {
			position.PieceID++
			position.Offset = 0
			piece, err = c.Root.PieceAt(ctx, position)
			if err != nil {
				return 0, err
			}
		}
		c.start, c.end = raw-position.Offset, raw-position.Offset+piece.Length
		c.encoding = piece.Encoding
	}
	width, err := source.EncodedRuneBytes(c.encoding, value)
	if err != nil || raw >= c.end || width > c.end-raw {
		return 0, ErrInvalid
	}
	return width, nil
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
	// buffer/used удерживают текущую UTF-8 порцию, не prefix всей строки.
	buffer []byte
	used   int
}

// advance достигает target на границе rune; возвращает raw offset и колонку rune.
func (c *coordinateCursor) advance(ctx context.Context, target uint64) (uint64, uint64, error) {
	if target < c.utf8Offset || target > c.line.Bytes {
		return 0, 0, ErrInvalid
	}
	for c.utf8Offset < target {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		if c.used == len(c.buffer) || !utf8.FullRune(c.buffer[c.used:]) {
			length := min(uint64(lineBufferBytes), c.line.Bytes-c.utf8Offset)
			if cap(c.buffer) < int(length) {
				c.buffer = make([]byte, int(length))
			} else {
				c.buffer = c.buffer[:length]
			}
			n, err := c.line.ReadAt(ctx, c.buffer, c.utf8Offset)
			if err != nil && !errors.Is(err, io.EOF) || n != len(c.buffer) {
				return 0, 0, errors.Join(err, io.ErrUnexpectedEOF)
			}
			c.used = 0
		}
		r, n := utf8.DecodeRune(c.buffer[c.used:])
		if r == utf8.RuneError && n == 1 || uint64(n) > target-c.utf8Offset {
			return 0, 0, ErrInvalid
		}
		width, err := c.coordinates.RuneBytes(ctx, c.raw, r)
		if err != nil {
			return 0, 0, err
		}
		c.raw, err = document.Add64(c.raw, width)
		if err != nil {
			return 0, 0, err
		}
		c.utf8Offset += uint64(n)
		c.runes++
		c.used += n
	}
	return c.raw, c.runes, nil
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
// ctx задаёт отмену; начала и концы должны быть монотонными UTF-8 границами.
// Возвращает ошибку кодировки/дерева/границ; документы и представления не меняются.
func (m *LineMapper) Map(ctx context.Context, match Match) (MappedMatch, error) {
	if m == nil || ctx == nil || match.Start > match.End {
		return MappedMatch{}, ErrInvalid
	}
	start, column, err := m.start.advance(ctx, match.Start)
	if err != nil {
		return MappedMatch{}, err
	}
	end, _, err := m.end.advance(ctx, match.End)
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
	utf8Start, err := document.Add64(m.line.UTF8Start, match.Start)
	if err != nil {
		return MappedMatch{}, err
	}
	utf8End, err := document.Add64(m.line.UTF8Start, match.End)
	if err != nil {
		return MappedMatch{}, err
	}
	return MappedMatch{Revision: m.revision, Range: document.DocRange{Start: a, End: b}, RawStart: start, RawEnd: end, UTF8Start: utf8Start, UTF8End: utf8End, RuneColumn: column}, nil
}
