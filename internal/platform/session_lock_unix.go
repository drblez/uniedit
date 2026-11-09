//go:build linux || darwin

package platform

import (
	"context"
	"golang.org/x/sys/unix"
)

// LockSession получает неблокирующую эксклюзивную flock до первого изменения
// registry. ctx задаёт deadline syscall; успех означает владение до Close файла
// или фактического выхода worker. Ошибка конкуренции возвращается без ожидания
// и без удаления lock-файла; сам файл не является доказательством живого процесса.
func (f *StateFile) LockSession(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready || !f.writable {
		return ErrPermissions
	}
	return safeError(f.gate.Do(ctx, IOCall{Kind: PermissionsCall, Handle: f.file.token}, func() error { return unix.Flock(f.file.fd, unix.LOCK_EX|unix.LOCK_NB) }))
}
