//go:build windows

package platform

import (
	"context"
	"golang.org/x/sys/windows"
)

// LockSession блокирует первый byte registry эксклюзивно с FAIL_IMMEDIATELY.
// ctx задаёт deadline вызова. Успех удерживается capability StateFile до Close
// либо выхода worker; ошибка конкуренции не запускает ожидание или удаление файла.
func (f *StateFile) LockSession(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready || !f.writable {
		return ErrPermissions
	}
	return safeError(f.gate.Do(ctx, IOCall{Kind: PermissionsCall, Handle: f.file.token}, func() error {
		var overlapped windows.Overlapped
		return windows.LockFileEx(f.file.handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	}))
}
