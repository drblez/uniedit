//go:build linux || darwin

package platform

import (
	"context"
	"math"

	"golang.org/x/sys/unix"
)

// Shrink усекает открытый writable файл до size под одним файловым owner lock.
// ctx/gate контролируют Stat и Ftruncate; увеличение размера запрещено.
// Возвращает ошибку границ/прав/I/O; Sync вызывается отдельно перед checkpoint.
func (file *StateFile) Shrink(ctx context.Context, size uint64) error {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return ErrClosed
	}
	if !file.writable || size > math.MaxInt64 {
		return ErrInvalid
	}
	var stat unix.Stat_t
	if err := file.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.file.token}, func() error { return unix.Fstat(file.file.fd, &stat) }); err != nil {
		return safeError(err)
	}
	if stat.Size < 0 || size > uint64(stat.Size) {
		return ErrInvalid
	}
	if size == uint64(stat.Size) {
		return ctx.Err()
	}
	return safeError(file.gate.Do(ctx, IOCall{Kind: ShrinkCall, Handle: file.file.token}, func() error { return unix.Ftruncate(file.file.fd, int64(size)) }))
}
