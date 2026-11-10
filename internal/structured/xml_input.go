package structured

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
)

// xmlInput допускает high water до выделений raw token и encoding/xml.
// Bytes до InputOffset освобождаются логически, one-byte lookahead сохраняется;
// backing memory/decoder buffers удерживают lease до окончания всего прохода.
type xmlInput struct {
	position Position
	cr       bool
	progress func(Position) error
	ctx      context.Context
	input    *bufio.Reader
	admit    Admission
	data     []byte
	base     uint64
	release  func()
	failure  error
}

// ReadByte выдаёт один byte parser, резервируя консервативный token peak заранее.
func (r *xmlInput) ReadByte() (byte, error) {
	if err := r.ctx.Err(); err != nil {
		r.failure = err
		return 0, err
	}
	if uint64(len(r.data)) >= math.MaxInt64-r.base {
		r.failure = errors.New("XML: переполнение позиции")
		return 0, r.failure
	}
	if len(r.data) == cap(r.data) {
		if cap(r.data) > math.MaxInt/2 {
			r.failure = errors.New("XML: переполнение токена")
			return 0, r.failure
		}
		capacity := max(4096, cap(r.data)*2)
		if uint64(capacity) > math.MaxUint64/32 {
			r.failure = errors.New("XML: переполнение допуска")
			return 0, r.failure
		}
		release, err := r.admit(r.ctx, uint64(capacity)*32)
		if err != nil {
			r.failure = err
			return 0, err
		}
		if release == nil {
			r.failure = errors.New("XML: нет допуска токена")
			return 0, r.failure
		}
		data := make([]byte, len(r.data), capacity)
		copy(data, r.data)
		if r.release != nil {
			r.release()
		}
		r.release = release
		r.data = data
	}
	b, err := r.input.ReadByte()
	if err != nil {
		if !errors.Is(err, io.EOF) {
			r.failure = err
		}
		return 0, err
	}
	r.data = append(r.data, b)
	r.position, r.cr = advanceXMLPosition(r.position, r.cr, []byte{b})
	if r.position.Offset%(64<<10) == 0 && r.progress != nil {
		if err = r.progress(r.position); err != nil {
			r.failure = err
			return 0, err
		}
	}
	return b, nil
}

// Read поддерживает обязательный io.Reader при CharsetReader без новой декодировки.
func (r *xmlInput) Read(data []byte) (int, error) {
	for i := range data {
		b, err := r.ReadByte()
		if err != nil {
			return i, err
		}
		data[i] = b
	}
	return len(data), nil
}

// span заимствует точные физические bytes одного RawToken.
func (r *xmlInput) span(start, end uint64) ([]byte, error) {
	if start < r.base || end < start || end-r.base > uint64(len(r.data)) {
		return nil, errors.New("XML: неверная граница токена")
	}
	return r.data[start-r.base : end-r.base], nil
}

// consume оставляет только decoder lookahead, сохраняя admitted high water.
func (r *xmlInput) consume(end uint64) {
	count := int(end - r.base)
	copy(r.data, r.data[count:])
	r.data = r.data[:len(r.data)-count]
	r.base = end
}

// close освобождает high-water lease, когда decoder/raw strings больше не нужны.
func (r *xmlInput) close() {
	if r.release != nil {
		r.release()
	}
}

// advanceXMLPosition считает исходные Unicode columns, сохраняя CRLF между токенами.
func advanceXMLPosition(position Position, cr bool, data []byte) (Position, bool) {
	for _, b := range data {
		position.Offset++
		if b == '\r' {
			position.Line++
			position.Column = 1
			cr = true
		} else if b == '\n' {
			if !cr {
				position.Line++
			}
			position.Column = 1
			cr = false
		} else {
			if b&0xc0 != 0x80 {
				position.Column++
			}
			cr = false
		}
	}
	return position, cr
}
