package search

import (
	"context"
	"crypto/sha256"
	"encoding"
	"hash"
)

// prefixTracker хеширует каждый raw chunk один раз и удерживает только текущие
// ≤64 КиБ. Полный checkpoint внутри chunk восстанавливается из SHA state до него.
type prefixTracker struct {
	// ctx ограничивает callback; digest содержит весь уже прочитанный raw поток.
	ctx    context.Context
	digest hash.Hash
	// count/start — глобальные raw offsets; before — сериализованное SHA state до data.
	count, start uint64
	before       []byte
	data         []byte
}

// newPrefixTracker принимает уже проверенный digest на count либо пустой новый поток.
func newPrefixTracker(ctx context.Context, digest hash.Hash, count uint64) (*prefixTracker, error) {
	if digest == nil {
		digest = sha256.New()
	}
	marshaler, ok := digest.(encoding.BinaryMarshaler)
	if !ok {
		return nil, ErrInvalid
	}
	state, err := marshaler.MarshalBinary()
	if err != nil {
		return nil, err
	}
	return &prefixTracker{ctx: ctx, digest: digest, count: count, start: count, before: state, data: make([]byte, 0, lineBufferBytes)}, nil
}

// observe копирует заимствованный текущий raw chunk до его переиспользования decoder.
func (p *prefixTracker) observe(offset uint64, data []byte) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if offset != p.count || len(data) > lineBufferBytes {
		return ErrInvalid
	}
	state, err := p.digest.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return err
	}
	p.before, p.start = state, offset
	p.data = append(p.data[:0], data...)
	_, _ = p.digest.Write(data)
	p.count += uint64(len(data))
	return nil
}

// prefix вычисляет SHA полного line boundary в текущем chunk за O(chunk),
// не перехешируя все ранее подтверждённые bytes.
func (p *prefixTracker) prefix(end uint64) ([32]byte, error) {
	if end < p.start || end > p.count {
		return [32]byte{}, ErrInvalid
	}
	digest := sha256.New()
	if err := digest.(encoding.BinaryUnmarshaler).UnmarshalBinary(p.before); err != nil {
		return [32]byte{}, err
	}
	_, _ = digest.Write(p.data[:end-p.start])
	var out [32]byte
	copy(out[:], digest.Sum(nil))
	return out, nil
}

// RawPrefixTracker предоставляет общий bounded hash потока для derived jobs.
// Он удерживает ≤64 КиБ текущего raw chunk; полное содержимое не сохраняется.
type RawPrefixTracker struct{ tracker *prefixTracker }

// NewRawPrefixTracker принимает ctx, проверенный digest/count прежнего prefix
// либо nil/0 для нового потока. Возвращает tracker/ошибку; digest переходит под
// последовательное владение tracker до окончания чтения.
func NewRawPrefixTracker(ctx context.Context, digest hash.Hash, count uint64) (*RawPrefixTracker, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	tracker, err := newPrefixTracker(ctx, digest, count)
	if err != nil {
		return nil, err
	}
	return &RawPrefixTracker{tracker: tracker}, nil
}

// Observe принимает следующий raw chunk data по точному offset, заимствует его
// до возврата и хранит bounded копию. Возвращает ошибку порядка/размера/Cancel.
func (p *RawPrefixTracker) Observe(offset uint64, data []byte) error {
	if p == nil || p.tracker == nil {
		return ErrInvalid
	}
	return p.tracker.observe(offset, data)
}

// Prefix возвращает SHA-256 полного raw prefix до end текущего chunk либо ошибку
// границы. Прошлые chunks не перечитываются и не хешируются повторно.
func (p *RawPrefixTracker) Prefix(end uint64) ([32]byte, error) {
	if p == nil || p.tracker == nil {
		return [32]byte{}, ErrInvalid
	}
	return p.tracker.prefix(end)
}

// Bytes возвращает число реально полученных raw bytes, не размер источника.
func (p *RawPrefixTracker) Bytes() uint64 {
	if p == nil || p.tracker == nil {
		return 0
	}
	return p.tracker.count
}
