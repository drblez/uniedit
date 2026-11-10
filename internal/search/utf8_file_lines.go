package search

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// appendUTF8 копирует уже проверенный span без EOL сразу в bounded line buffer.
// Перенос в scratch делается на границе rune; ни длина строки, ни число строк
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
		for n < len(data) && n > 0 && !utf8.RuneStart(data[n]) {
			n--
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

// consumeUTF8 использует byte delimiters после strict UTF-8 validation, не
// вызывает DecodedRune callback для каждого ASCII символа. pendingCR сохраняет
// прежнюю семантику CRLF и границы checkpoint при split read/ошибке следующего rune.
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

// utf8FileError получает тот же CodecError с абсолютным offset, что общий codec.
// Медленный scalar путь нужен только для первой повреждённой/обрезанной точки.
func utf8FileError(ctx context.Context, data []byte, raw, logical uint64, bom bool) error {
	d, err := source.RestoreDecoder(source.DecoderState{Encoding: document.UTF8, BOM: bom, BOMDone: true, InputOffset: raw, UTF8Offset: document.Count{Known: true, Value: logical}})
	if err != nil {
		return err
	}
	if err = d.Feed(ctx, data, true, func(source.DecodedRune) error { return ErrInvalid }); err != nil {
		return err
	}
	return source.ErrInvalidEncoding
}

// scanUTF8FileLines читает тот же immutable file input без отдельного prepass.
// state — проверенный decoder checkpoint, line — следующий исходный номер.
// Observer видит каждый raw byte ровно один раз, включая BOM/неполный хвост.
// При malformed chunk сначала выдаётся valid prefix: уже подтверждённые строки
// не исчезают из-за ошибочного байта позднее в той же транспортной порции.
func scanUTF8FileLines(ctx context.Context, reader PrefixReader, size uint64, state source.DecoderState, line uint64, scratch LineScratch, observer func(uint64, []byte) error, emit func(PreparedLine) error) error {
	if ctx == nil || reader == nil || emit == nil || state.Encoding != document.UTF8 || state.CarryBytes != 0 || !state.UTF8Offset.Known || state.InputOffset > size || line == 0 {
		return ErrInvalid
	}
	rawStart := state.InputOffset
	if !state.BOMDone {
		rawStart = 3
	}
	parser := newLineParser(ctx, rawStart, state.UTF8Offset.Value, line, scratch, emit)
	buffer := make([]byte, lineBufferBytes+utf8.UTFMax)
	offset := state.InputOffset
	carry := 0
	for offset < size {
		if err := ctx.Err(); err != nil {
			return err
		}
		count := min(size-offset, uint64(lineBufferBytes))
		n, err := reader.ReadAt(ctx, buffer[carry:carry+int(count)], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if uint64(n) != count {
			return source.ErrStaleSource
		}
		if observer != nil {
			if err = observer(offset, buffer[carry:carry+n]); err != nil {
				return err
			}
		}
		spanRaw := offset - uint64(carry)
		offset += count
		data := buffer[:carry+n]
		carry = 0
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
		if utf8.Valid(data) {
			if err = parser.consumeUTF8(data, spanRaw); err != nil {
				return err
			}
			continue
		}
		valid := 0
		for valid < len(data) {
			r, width := utf8.DecodeRune(data[valid:])
			if r == utf8.RuneError && width == 1 {
				break
			}
			valid += width
		}
		if err = parser.consumeUTF8(data[:valid], spanRaw); err != nil {
			return err
		}
		if !utf8.FullRune(data[valid:]) && offset < size {
			carry = copy(buffer, data[valid:])
			continue
		}
		badRaw := spanRaw + uint64(valid)
		return utf8FileError(ctx, data[valid:], badRaw, state.UTF8Offset.Value+badRaw-rawStart, state.BOM)
	}
	if !state.BOMDone {
		decoder, err := source.RestoreDecoder(state)
		if err != nil {
			return err
		}
		return decoder.Feed(ctx, nil, true, func(source.DecodedRune) error { return ErrInvalid })
	}
	if carry != 0 {
		return utf8FileError(ctx, buffer[:carry], offset-uint64(carry), state.UTF8Offset.Value+offset-uint64(carry)-rawStart, state.BOM)
	}
	return parser.finish()
}
