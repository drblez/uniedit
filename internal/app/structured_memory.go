package app

import (
	"context"
	"errors"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/structured"
)

// structuredBudget допускает chunks до parser allocations и удерживает high water
// до конца job. Короткие соседние элементы не требуют повторного OS/RPC memory sample.
type structuredBudget struct {
	admit             structured.Admission
	current, capacity uint64
	releases          []func()
}

// reserve выдаёт sublease только после настоящего admission недостающей ёмкости.
func (b *structuredBudget) reserve(ctx context.Context, n uint64) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if n > math.MaxUint64-b.current {
		return nil, ErrInvalid
	}
	needed := b.current + n
	if needed > b.capacity {
		extra := max(uint64(1<<20), needed-b.capacity)
		if extra > math.MaxUint64-b.capacity {
			return nil, ErrInvalid
		}
		release, err := b.admit(ctx, extra)
		if err != nil {
			return nil, err
		}
		if release == nil {
			return nil, ErrInvalid
		}
		b.capacity += extra
		b.releases = append(b.releases, release)
	}
	b.current = needed
	released := false
	return func() {
		if !released {
			released = true
			b.current -= n
		}
	}, nil
}

// close освобождает все настоящие leases лишь после окончания parser/decoder.
func (b *structuredBudget) close() error {
	for _, release := range b.releases {
		release()
	}
	b.releases = nil
	b.capacity = 0
	if b.current != 0 {
		return errors.New("структура: незавершённый допуск parser")
	}
	return nil
}
