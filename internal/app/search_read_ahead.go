package app

import (
	"context"
	"errors"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// searchReadAhead объединяет последовательные 64-КиБ decode reads в один
// bounded IPC read. Единственный 256-КиБ буфер входит в общий search admission;
// worker остаётся владельцем fd/deadlines, decoder/observer видят прежние порции.
type searchReadAhead struct {
	reader search.PrefixReader
	size   uint64
	start  uint64
	data   []byte
}

// ReadAt синхронно копирует запрошенные bytes в caller buffer. ctx задаёт отмену,
// offset неотрицательный, data ≤256 КиБ; возвращает EOF только на известном конце.
// Несовпадение фактической длины immutable источника даёт StaleSource.
func (r *searchReadAhead) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if ctx == nil || r.reader == nil || offset < 0 || len(data) > 256<<10 || r.size > math.MaxInt64 {
		return 0, search.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if uint64(offset) >= r.size {
		if len(data) == 0 {
			return 0, nil
		}
		return 0, io.EOF
	}
	if len(data) == 0 {
		return 0, nil
	}
	count := min(uint64(len(data)), r.size-uint64(offset))
	copied := 0
	for uint64(copied) < count {
		at := uint64(offset) + uint64(copied)
		if at < r.start || at-r.start >= uint64(len(r.data)) {
			if cap(r.data) == 0 {
				r.data = make([]byte, 0, 256<<10)
			}
			next := min(uint64(cap(r.data)), r.size-at)
			r.data = r.data[:next]
			n, err := r.reader.ReadAt(ctx, r.data, int64(at))
			if err != nil && !errors.Is(err, io.EOF) {
				r.data = r.data[:0]
				return copied, err
			}
			if uint64(n) != next {
				r.data = r.data[:0]
				return copied, source.ErrStaleSource
			}
			r.start = at
		}
		n := copy(data[copied:count], r.data[at-r.start:])
		copied += n
		if err := ctx.Err(); err != nil {
			return copied, err
		}
	}
	if copied < len(data) {
		return copied, io.EOF
	}
	return copied, nil
}
