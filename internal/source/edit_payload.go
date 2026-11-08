package source

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"math"
)

// EditPayload — единственный последовательный потребитель native Data порций.
// Его буфер ограничен 64 КиБ, общий объём вставки не ограничивается размером кадра.
// Backend builder принадлежит state worker; метод не вызывается на Qt-потоке.
type EditPayload struct {
	builder  *document.StoreBuilder
	encoder  *Encoder
	buffer   [64 << 10]byte
	used     int
	received uint64
	closed   bool
}

func NewEditPayload(builder *document.StoreBuilder) (*EditPayload, error) {
	if builder == nil {
		return nil, document.ErrInvalid
	}
	encoder, err := NewPieceEncoder(builder.Encoding())
	if err != nil {
		return nil, err
	}
	return &EditPayload{builder: builder, encoder: encoder}, nil
}
func (p *EditPayload) Abort() {
	if p == nil {
		return
	}
	p.closed = true
	p.builder.Abort()
	p.used = 0
}
func (p *EditPayload) flush(ctx context.Context) error {
	if p.used == 0 {
		return nil
	}
	_, err := p.builder.Append(ctx, p.buffer[:p.used])
	if err == nil {
		p.used = 0
	}
	return err
}
func (p *EditPayload) emit(ctx context.Context, data []byte) error {
	for len(data) > 0 {
		count := copy(p.buffer[p.used:], data)
		p.used += count
		data = data[count:]
		if p.used == len(p.buffer) {
			if err := p.flush(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}
func (p *EditPayload) Append(ctx context.Context, offset uint64, data []byte) error {
	if p == nil || ctx == nil || p.closed {
		return document.ErrInvalid
	}
	if offset != p.received || len(data) == 0 || len(data) > 256<<10 || uint64(len(data)) > math.MaxUint64-p.received {
		p.Abort()
		return document.ErrSequence
	}
	for len(data) > 0 {
		count := min(len(data), 64<<10)
		if err := p.encoder.Feed(ctx, data[:count], false, func(bytes []byte) error { return p.emit(ctx, bytes) }); err != nil {
			p.Abort()
			return err
		}
		p.received += uint64(count)
		data = data[count:]
	}
	return nil
}
func (p *EditPayload) Seal(ctx context.Context, expectedUTF8Bytes uint64) (*document.ImmutableStore, error) {
	if p == nil || ctx == nil || p.closed {
		return nil, document.ErrInvalid
	}
	if expectedUTF8Bytes != p.received {
		p.Abort()
		return nil, document.ErrSequence
	}
	if err := p.encoder.Feed(ctx, nil, true, func(bytes []byte) error { return p.emit(ctx, bytes) }); err != nil {
		p.Abort()
		return nil, err
	}
	if err := p.flush(ctx); err != nil {
		p.Abort()
		return nil, err
	}
	p.closed = true
	if p.received == 0 {
		p.builder.Abort()
		return nil, nil
	}
	return p.builder.Seal(ctx)
}
