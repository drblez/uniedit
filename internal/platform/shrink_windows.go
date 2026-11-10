package platform

import (
	"context"
	"math"

	"golang.org/x/sys/windows"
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
	var info windows.ByHandleFileInformation
	if err := file.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.file.token}, func() error { return windows.GetFileInformationByHandle(file.file.handle, &info) }); err != nil {
		return safeError(err)
	}
	current := uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
	if size > current {
		return ErrInvalid
	}
	if size == current {
		return ctx.Err()
	}
	return safeError(file.gate.Do(ctx, IOCall{Kind: ShrinkCall, Handle: file.file.token}, func() error { return windows.Ftruncate(file.file.handle, int64(size)) }))
}
