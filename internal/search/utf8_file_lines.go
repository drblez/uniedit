package search

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// appendUTF8 копирует span проекции без EOL сразу в bounded line buffer.
// Перенос в scratch делается на границе единицы; ни длина строки, ни число строк
// не ограничены размером этой рабочей порции.
func (d *lineDraft) appendUTF8(ctx context.Context, data []byte, raw uint64) error {
	if uint64(len(data)) > math.MaxUint64-d.line.Bytes {
		return ErrInvalid
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(len(data), cap(d.buffer)-len(d.buffer))
		// Байты продолжения вне последовательности — самостоятельные единицы.
		// UnitBoundary отступает не дальше 3 байтов; поиск RuneStart на их серии
		// дошёл бы до нуля, и сброс повторялся бы без продвижения.
		if n < len(data) {
			n = source.UnitBoundary(document.UTF8, data, n)
		}
		if n == 0 {
			if err := d.flush(ctx); err != nil {
				return err
			}
			continue
		}
		d.buffer = append(d.buffer, data[:n]...)
		d.line.Bytes += uint64(n)
		raw += uint64(n)
		d.line.RawEnd = raw
		data = data[n:]
		if len(data) > 0 {
			if err := d.flush(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// consumeUTF8 использует byte delimiters без проверки UTF-8: проекция UTF-8
// совпадает с исходными байтами, включая недопустимые, а CR и LF не входят в
// многобайтовые последовательности. DecodedRune callback для каждого ASCII
// символа не вызывается. pendingCR сохраняет прежнюю семантику CRLF и границы
// checkpoint при split read.
func (p *lineParser) consumeUTF8(data []byte, raw uint64) error {
	for len(data) > 0 {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		if p.pendingCR != nil {
			cr := p.pendingCR
			p.pendingCR = nil
			ending, next := document.CR, cr.RawEnd
			if data[0] == '\n' {
				ending, next = document.CRLF, raw+1
				data = data[1:]
				raw++
			}
			if err := p.draft.finish(p.ctx, cr.RawStart, next, ending, p.emit); err != nil {
				return err
			}
			if len(data) == 0 {
				return nil
			}
		}
		end := bytes.IndexAny(data, "\r\n")
		if end < 0 {
			return p.draft.appendUTF8(p.ctx, data, raw)
		}
		if err := p.draft.appendUTF8(p.ctx, data[:end], raw); err != nil {
			return err
		}
		raw += uint64(end)
		if data[end] == '\r' {
			p.pendingCR = &source.DecodedRune{RawStart: raw, RawEnd: raw + 1}
		} else if err := p.draft.finish(p.ctx, raw, raw+1, document.LF, p.emit); err != nil {
			return err
		}
		raw++
		data = data[end+1:]
	}
	return nil
}

// scanUTF8FileLines читает тот же immutable file input без отдельного prepass.
// state — проверенный decoder checkpoint, line — следующий исходный номер.
// Observer видит каждый raw byte ровно один раз, включая BOM/неполный хвост.
// Недопустимые байты и незавершённая последовательность в конце входят в строки
// как есть, так же как их выдаёт общий decoder.
func scanUTF8FileLines(ctx context.Context, reader PrefixReader, size uint64, state source.DecoderState, line uint64, scratch LineScratch, observer func(uint64, []byte) error, emit func(PreparedLine) error) error {
	if ctx == nil || reader == nil || emit == nil || state.Encoding != document.UTF8 || state.CarryBytes != 0 || !state.UTF8Offset.Known || state.InputOffset > size || line == 0 {
		return ErrInvalid
	}
	rawStart := state.InputOffset
	if !state.BOMDone {
		rawStart = 3
	}
	parser := newLineParser(ctx, rawStart, state.UTF8Offset.Value, line, scratch, emit)
	buffer := make([]byte, lineBufferBytes)
	offset := state.InputOffset
	for offset < size {
		if err := ctx.Err(); err != nil {
			return err
		}
		count := min(size-offset, uint64(lineBufferBytes))
		n, err := reader.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if uint64(n) != count {
			return source.ErrStaleSource
		}
		if observer != nil {
			if err = observer(offset, buffer[:n]); err != nil {
				return err
			}
		}
		spanRaw := offset
		offset += count
		data := buffer[:n]
		if !state.BOMDone {
			if !bytes.HasPrefix(data, []byte{239, 187, 191}) {
				decoder, err := source.RestoreDecoder(state)
				if err != nil {
					return err
				}
				return decoder.Feed(ctx, data, true, func(source.DecodedRune) error { return ErrInvalid })
			}
			data = data[3:]
			spanRaw += 3
			state.BOMDone = true
		}
		if err = parser.consumeUTF8(data, spanRaw); err != nil {
			return err
		}
	}
	if !state.BOMDone {
		decoder, err := source.RestoreDecoder(state)
		if err != nil {
			return err
		}
		return decoder.Feed(ctx, nil, true, func(source.DecodedRune) error { return ErrInvalid })
	}
	return parser.finish()
}
