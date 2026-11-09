//go:build windows

package platform

import (
	"context"
	"errors"
	"golang.org/x/sys/windows"
)

// cacheDeleteMode используется только внутренним NT open; по RPC этот mode запрещён.
const cacheDeleteMode OpenMode = 255

// RemoveCache удаляет private CacheObject name через NT capability каталога.
// ctx ограничивает Open/permission/disposition/Close. Caller подтверждает отсутствие
// собственных читателей; Root/Base/Add/WAL и произвольные пути не принимаются.
// Неподтверждённый handle остаётся во владении StateDir до Close/выхода worker.
func (dir *StateDir) RemoveCache(ctx context.Context, name ObjectName) (failure error) {
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if name.Validate() != nil || name.Kind != CacheObject {
		return ErrPermissions
	}
	if !dir.ready {
		return ErrClosed
	}
	file, err := openNative(ctx, dir.gate, dir.current.handle, objectFilename(name), false, cacheDeleteMode, nil)
	if file == nil {
		return safeError(err)
	}
	dir.owned = append(dir.owned, file)
	defer func() { failure = errors.Join(failure, safeError(file.close(ctx, dir.gate))) }()
	if err != nil {
		return safeError(err)
	}
	if err = verifyPrivate(ctx, dir.gate, file, dir.user.User.Sid); err != nil {
		return safeError(err)
	}
	var info windows.ByHandleFileInformation
	if err = dir.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return windows.GetFileInformationByHandle(file.handle, &info) }); err != nil {
		return safeError(err)
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return ErrPermissions
	}
	return safeError(dir.gate.Do(ctx, IOCall{Kind: UnlinkCall, Handle: file.token}, func() error {
		disposition := byte(1)
		return windows.SetFileInformationByHandle(file.handle, windows.FileDispositionInfo, &disposition, 1)
	}))
}
