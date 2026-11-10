package view

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math/bits"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// NavigationScale ограничивает только разрешение Qt scrollbar, не размер файла.
const NavigationScale uint64 = 1_000_000

// NormalizeOffset переводит [0,size] raw offset в [0,NavigationScale].
// size/offset — uint64; возвращает значение/ошибку границ, без double overflow.
func NormalizeOffset(size, offset uint64) (uint64, error) {
	if offset > size {
		return 0, document.ErrInvalid
	}
	if size == 0 {
		return 0, nil
	}
	hi, lo := bits.Mul64(offset, NavigationScale)
	value, _ := bits.Div64(hi, lo, size)
	return value, nil
}

// OffsetFromNormalized возвращает raw offset для uint64 size и позиции scrollbar.
// Концы отображаются точно; промежуточные значения округляются вниз без float.
func OffsetFromNormalized(size, value uint64) (uint64, error) {
	if value > NavigationScale {
		return 0, document.ErrInvalid
	}
	hi, lo := bits.Mul64(size, value)
	offset, _ := bits.Div64(hi, lo, NavigationScale)
	return offset, nil
}

// FileNavigator адресует SourceRoot без копии файла/готового полного индекса.
// Один caller владеет reader и проверяет metadata версии до/после операции.
type FileNavigator struct {
	// Reader/Version/Format закрепляют тот же открытый объект и strict codec.
	Reader  source.ReadAtBackend
	Version source.SourceVersion
	Format  document.Format
	// RootID адресует одно raw piece с 1, начинающееся после BOM.
	RootID document.RootID
	// Index необязателен; miss выполняет только нужное чтение с доступным Cancel.
	Index *source.SparseIndex
}

// bounds проверяет source контракт и возвращает BOM/text lengths.
func (n *FileNavigator) bounds() (preamble, size uint64, err error) {
	if n == nil || n.Reader == nil || n.Version.Validate() != nil || n.Format.Validate() != nil || n.RootID == 0 {
		return 0, 0, document.ErrInvalid
	}
	data, err := source.Preamble(n.Format)
	if err != nil || uint64(len(data)) > n.Version.Size {
		return 0, 0, source.ErrInvalidEncoding
	}
	return uint64(len(data)), n.Version.Size - uint64(len(data)), nil
}

// position создаёт глобальную координату без преобразования в Qt int.
func (n *FileNavigator) position(offset uint64) document.DocPosition {
	return document.DocPosition{RootID: n.RootID, PieceID: 1, Offset: offset}
}

// read требует полную bounded порцию внутри проверенного snapshot.
func (n *FileNavigator) read(ctx context.Context, data []byte, offset uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	count, err := n.Reader.ReadAt(ctx, data, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if count != len(data) {
		return source.ErrStaleSource
	}
	return nil
}

// validPosition не допускает координату другого root/piece и чтение после EOF.
func (n *FileNavigator) validPosition(ctx context.Context, p document.DocPosition) (uint64, uint64, error) {
	if ctx == nil {
		return 0, 0, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	bom, size, err := n.bounds()
	if err != nil {
		return 0, 0, err
	}
	if p.RootID != n.RootID || p.PieceID != 1 || p.Offset > size {
		return 0, 0, document.ErrStale
	}
	return bom, size, nil
}

// Align выравнивает произвольный raw offset текста по целому scalar и CRLF.
// ctx управляет I/O; backwards выбирает ближайшую границу до offset, иначе после.
// Возвращает глобальную позицию/ошибку, читая не более нескольких bytes.
func (n *FileNavigator) Align(ctx context.Context, offset uint64, backwards bool) (document.DocPosition, error) {
	p := n.position(offset)
	bom, size, err := n.validPosition(ctx, p)
	if err != nil {
		return document.DocPosition{}, err
	}
	if offset == size {
		return p, nil
	}
	start := offset - min(offset, uint64(4))
	end := offset + min(size-offset, uint64(8))
	if n.Format.Encoding == document.UTF16LE || n.Format.Encoding == document.UTF16BE {
		start -= start % 2
		end -= end % 2
	}
	data := make([]byte, end-start)
	if err = n.read(ctx, data, bom+start); err != nil {
		return document.DocPosition{}, err
	}
	unit := uint64(1)
	if n.Format.Encoding == document.UTF16LE || n.Format.Encoding == document.UTF16BE {
		unit = 2
		offset -= offset % 2
		var order binary.ByteOrder = binary.LittleEndian
		if n.Format.Encoding == document.UTF16BE {
			order = binary.BigEndian
		}
		// Позиция нечётного последнего байта — граница: он выдаётся отдельной
		// единицей. Внутри единицы находится только младший суррогат сразу после
		// старшего; одиночный суррогат — самостоятельная недопустимая единица.
		at := offset - start
		if at >= 2 && at+2 <= uint64(len(data)) {
			v, previous := order.Uint16(data[at:at+2]), order.Uint16(data[at-2:at])
			if v >= 0xdc00 && v <= 0xdfff && previous >= 0xd800 && previous <= 0xdbff {
				if backwards {
					offset -= 2
				} else {
					offset += 2
				}
			}
		}
	} else if n.Format.Encoding == document.UTF8 {
		// Недопустимые байты — самостоятельные единицы, поэтому граница ищется
		// UnitBoundary, а не по RuneStart. Окно содержит до 4 байтов перед offset и
		// до 8 после; его конец совпадает с концом данных только у конца файла.
		at := offset - start
		if boundary := uint64(source.UnitBoundary(document.UTF8, data, int(at))); boundary != at {
			offset = start + boundary
			if !backwards {
				_, width := utf8.DecodeRune(data[boundary:])
				offset += uint64(width)
			}
		}
	}
	// Внутренняя граница CR|LF не становится отдельной caret позицией.
	if offset >= unit && offset+unit <= size {
		var pair [4]byte
		if err = n.read(ctx, pair[:unit*2], bom+offset-unit); err != nil {
			return document.DocPosition{}, err
		}
		crlf := pair[0] == '\r' && pair[1] == '\n'
		if unit == 2 {
			var order binary.ByteOrder = binary.LittleEndian
			if n.Format.Encoding == document.UTF16BE {
				order = binary.BigEndian
			}
			crlf = order.Uint16(pair[:2]) == '\r' && order.Uint16(pair[2:]) == '\n'
		}
		if crlf {
			if backwards {
				offset -= unit
			} else {
				offset += unit
			}
		}
	}
	return n.position(offset), nil
}

// StepScalar перемещает p на один целый символ/CRLF в направлении forward.
// ctx задаёт отмену; EOF/начало остаются на месте, текст/selection не меняются.
// Возвращает новую глобальную позицию либо ошибку версии/кодировки/I/O.
func (n *FileNavigator) StepScalar(ctx context.Context, p document.DocPosition, forward bool) (document.DocPosition, error) {
	_, size, err := n.validPosition(ctx, p)
	if err != nil {
		return document.DocPosition{}, err
	}
	if forward {
		if p.Offset == size {
			return p, nil
		}
		step := uint64(1)
		if n.Format.Encoding == document.UTF16LE || n.Format.Encoding == document.UTF16BE {
			step = 2
		}
		return n.Align(ctx, p.Offset+min(step, size-p.Offset), false)
	}
	if p.Offset == 0 {
		return p, nil
	}
	return n.Align(ctx, p.Offset-1, true)
}

// runes декодирует только нужный bounded raw range; позиции остаются файловыми.
func (n *FileNavigator) runes(ctx context.Context, start, end uint64, emit func(source.DecodedRune) error) error {
	bom, size, err := n.bounds()
	if err != nil {
		return err
	}
	if start > end || end > size {
		return document.ErrInvalid
	}
	decoder, err := source.NewPieceDecoder(n.Format.Encoding, bom+start)
	if err != nil {
		return err
	}
	buffer := make([]byte, 64<<10)
	for offset := start; offset < end; {
		if err = ctx.Err(); err != nil {
			return err
		}
		count := min(uint64(len(buffer)), end-offset)
		if err = n.read(ctx, buffer[:count], bom+offset); err != nil {
			return err
		}
		offset += count
		if err = decoder.Feed(ctx, buffer[:count], offset == end, func(r source.DecodedRune) error { r.RawStart -= bom; r.RawEnd -= bom; return emit(r) }); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// MoveVertical перемещает p на delta исходных строк, сохраняя goal колонку.
// ctx задаёт отмену; goal с Known=false вычисляется из текущей строки, иначе
// сохраняет желаемую колонку после короткой строки. Возвращает позицию/goal/ошибку
// без изменения модели, с ограниченным чтением и без RAM массива длинной строки.
func (n *FileNavigator) MoveVertical(ctx context.Context, p document.DocPosition, delta int64, goal document.Count) (document.DocPosition, document.Count, error) {
	_, size, err := n.validPosition(ctx, p)
	if err != nil {
		return document.DocPosition{}, goal, err
	}
	start, err := n.LineEdge(ctx, p, false)
	if err != nil {
		return document.DocPosition{}, goal, err
	}
	if !goal.Known {
		goal = document.Count{Known: true}
		if err = n.runes(ctx, start.Offset, p.Offset, func(r source.DecodedRune) error {
			if r.Value == '\t' {
				goal.Value += 8 - goal.Value%8
			} else {
				if goal.Value == ^uint64(0) {
					return document.ErrOverflow
				}
				goal.Value++
			}
			return nil
		}); err != nil {
			return document.DocPosition{}, goal, err
		}
	}
	for delta != 0 {
		if err = ctx.Err(); err != nil {
			return document.DocPosition{}, goal, err
		}
		var nextStart, nextEnd document.DocPosition
		if delta > 0 {
			end, edgeErr := n.LineEdge(ctx, p, true)
			if edgeErr != nil {
				return document.DocPosition{}, goal, edgeErr
			}
			if end.Offset == size {
				break
			}
			nextStart, err = n.StepScalar(ctx, end, true)
			delta--
			if err == nil {
				nextEnd, err = n.LineEdge(ctx, nextStart, true)
			}
		} else {
			start, edgeErr := n.LineEdge(ctx, p, false)
			if edgeErr != nil {
				return document.DocPosition{}, goal, edgeErr
			}
			if start.Offset == 0 {
				break
			}
			nextEnd, err = n.StepScalar(ctx, start, false)
			delta++
			if err == nil {
				nextStart, err = n.LineEdge(ctx, nextEnd, false)
			}
		}
		if err != nil {
			return document.DocPosition{}, goal, err
		}
		p = nextEnd
		column := uint64(0)
		found := errors.New("колонка найдена")
		if goal.Value == 0 {
			p = nextStart
			continue
		}
		err = n.runes(ctx, nextStart.Offset, nextEnd.Offset, func(r source.DecodedRune) error {
			width := uint64(1)
			if r.Value == '\t' {
				width = 8 - column%8
			}
			if goal.Value < column+width {
				p = n.position(r.RawStart)
				return found
			}
			column += width
			if column == goal.Value {
				p = n.position(r.RawEnd)
				return found
			}
			return nil
		})
		if err != nil && !errors.Is(err, found) {
			return document.DocPosition{}, goal, err
		}
	}
	return p, goal, nil
}

// LineEdge ищет Home либо End текущей исходной строки bounded обратным/прямым
// чтением. ctx задаёт Cancel; p — глобальная позиция, end=true исключает EOL.
// Возвращает исходную границу без массива всей строки/полного строкового индекса.
func (n *FileNavigator) LineEdge(ctx context.Context, p document.DocPosition, end bool) (document.DocPosition, error) {
	bom, size, err := n.validPosition(ctx, p)
	if err != nil {
		return document.DocPosition{}, err
	}
	unit := uint64(1)
	if n.Format.Encoding == document.UTF16LE || n.Format.Encoding == document.UTF16BE {
		unit = 2
	}
	// Конец данных после нечётного последнего байта UTF-16 — тоже граница.
	if p.Offset%unit != 0 && p.Offset != size {
		return document.DocPosition{}, document.ErrInvalid
	}
	buffer := make([]byte, 64<<10)
	position := p.Offset
	for end && position < size || !end && position > 0 {
		start, count := position, min(uint64(len(buffer)), size-position)
		if !end {
			count = min(uint64(len(buffer)), position)
			start = position - count
			// От нечётного конца UTF-16 начало порции выравнивается на чётное,
			// чтобы единицы читались с их начала; нечётный байт не бывает EOL.
			start += start % unit
			count = position - start
		}
		if err = n.read(ctx, buffer[:count], bom+start); err != nil {
			return document.DocPosition{}, err
		}
		found := int64(-1)
		if unit == 1 {
			if end {
				found = int64(bytes.IndexAny(buffer[:count], "\r\n"))
			} else {
				found = int64(bytes.LastIndexAny(buffer[:count], "\r\n"))
			}
		} else {
			var order binary.ByteOrder = binary.LittleEndian
			if n.Format.Encoding == document.UTF16BE {
				order = binary.BigEndian
			}
			for i := uint64(0); i+2 <= count; i += 2 {
				v := order.Uint16(buffer[i : i+2])
				if v == '\r' || v == '\n' {
					found = int64(i)
					if end {
						break
					}
				}
			}
		}
		if found >= 0 {
			offset := start + uint64(found)
			if !end {
				offset += unit
			}
			return n.position(offset), nil
		}
		if end {
			position += count
		} else {
			position = start
		}
	}
	return n.position(position), nil
}

// LocateLine находит исходную line с 1, используя доступную опору либо свой
// необходимый проход. ctx/reader задают отмену; progress получает raw done/total.
// Возвращает начало строки/ошибку, включая EOF при несуществующей строке.
// До успеха caller сохраняет cursor/selection; отдельного полного prepass нет.
func (n *FileNavigator) LocateLine(ctx context.Context, line uint64, progress func(uint64, uint64) error) (document.DocPosition, error) {
	bom, _, err := n.validPosition(ctx, n.position(0))
	if err != nil {
		return document.DocPosition{}, err
	}
	if line == 0 {
		return document.DocPosition{}, document.ErrInvalid
	}
	if line == 1 {
		return n.position(0), nil
	}
	decoder, err := source.NewDecoder(n.Format.Encoding, n.Format.BOM)
	if err != nil {
		return document.DocPosition{}, err
	}
	lines := source.NewLineCounter(1, bom)
	offset := uint64(0)
	origin := source.AnchorOrigin{SourceVersion: n.Version}
	if n.Index != nil {
		anchor, ok, lookupErr := n.Index.BeforeLine(origin, line)
		if lookupErr != nil {
			return document.DocPosition{}, lookupErr
		}
		if ok {
			if anchor.Lines.Line == line {
				return n.position(anchor.CurrentLineStart - bom), nil
			}
			decoder, err = source.RestoreDecoder(anchor.Decoder)
			if err != nil {
				return document.DocPosition{}, err
			}
			lines, err = source.RestoreLineCounter(anchor.Lines)
			if err != nil {
				return document.DocPosition{}, err
			}
			offset = anchor.RawOffset
		}
	}
	found := errors.New("исходная строка найдена")
	target := uint64(0)
	consume := func(r source.DecodedRune) error {
		ending, ok, err := lines.Feed(r)
		if err != nil {
			return err
		}
		if ok && ending.Line+1 == line {
			target = ending.NextLineStart
			return found
		}
		return nil
	}
	buffer := make([]byte, 64<<10)
	for offset < n.Version.Size {
		if err = ctx.Err(); err != nil {
			return document.DocPosition{}, err
		}
		count := min(uint64(len(buffer)), n.Version.Size-offset)
		if err = n.read(ctx, buffer[:count], offset); err != nil {
			return document.DocPosition{}, err
		}
		final := offset+count == n.Version.Size
		err = decoder.Feed(ctx, buffer[:count], final, consume)
		if errors.Is(err, found) {
			return n.rememberLine(line, target, bom)
		}
		if err != nil {
			return document.DocPosition{}, err
		}
		offset += count
		if n.Index != nil {
			state, ls := decoder.Checkpoint(), lines.State()
			anchor := source.SparseAnchor{Origin: origin, RawOffset: state.InputOffset, UTF8Offset: state.UTF8Offset, CompletedLines: document.Count{Known: true, Value: ls.Line - 1}, CurrentLineStart: ls.LineStart, Decoder: state, Lines: ls, PendingCR: ls.PendingCR}
			if err = n.Index.Add(anchor); err != nil {
				return document.DocPosition{}, err
			}
		}
		if progress != nil {
			if err = progress(offset, n.Version.Size); err != nil {
				return document.DocPosition{}, err
			}
		}
	}
	ending, ok, err := lines.Finish()
	if err != nil {
		return document.DocPosition{}, err
	}
	if ok && ending.Line+1 == line {
		return n.rememberLine(line, ending.NextLineStart, bom)
	}
	return document.DocPosition{}, io.EOF
}

// rememberLine сохраняет известное начало без выдуманного глобального UTF-8 count.
func (n *FileNavigator) rememberLine(line, raw, bom uint64) (document.DocPosition, error) {
	if raw < bom || raw > n.Version.Size {
		return document.DocPosition{}, source.ErrStaleSource
	}
	if n.Index != nil {
		state := source.DecoderState{Encoding: n.Format.Encoding, BOM: n.Format.BOM, BOMDone: true, InputOffset: raw}
		lines := source.NewLineCounter(line, raw).State()
		anchor := source.SparseAnchor{Origin: source.AnchorOrigin{SourceVersion: n.Version}, RawOffset: raw, CompletedLines: document.Count{Known: true, Value: line - 1}, CurrentLineStart: raw, Decoder: state, Lines: lines}
		if err := n.Index.Add(anchor); err != nil {
			return document.DocPosition{}, err
		}
	}
	return n.position(raw - bom), nil
}
