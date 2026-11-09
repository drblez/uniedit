//go:build linux || darwin

package platform

import (
	"context"
	"golang.org/x/sys/unix"
)

// RemoveCache удаляет только private CacheObject name относительно capability
// каталога. ctx задаёт deadline Unlink; caller предварительно подтверждает Close
// всех собственных пользователей файла. Возвращает ошибку разрешения/I/O, не
// обращается к Root/Base/Add/WAL и не разрешает пути/ссылки за пределами каталога.
func (dir *StateDir) RemoveCache(ctx context.Context, name ObjectName) error {
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if name.Validate() != nil || name.Kind != CacheObject {
		return ErrPermissions
	}
	if !dir.ready {
		return ErrClosed
	}
	return safeError(dir.gate.Do(ctx, IOCall{Kind: UnlinkCall, Handle: dir.current.token}, func() error { return unix.Unlinkat(dir.current.fd, objectFilename(name), 0) }))
}
