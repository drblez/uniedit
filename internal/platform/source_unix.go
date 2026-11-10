//go:build linux || darwin

package platform

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
	"path/filepath"
	"runtime"
)

// refreshLocalMetadata наблюдает размер, mtime, права и число ссылок того же открытого readonly handle.
func refreshLocalMetadata(ctx context.Context, file *LocalFile) (source.Metadata, error) {
	var stat unix.Stat_t
	err := file.data.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.data.file.token}, func() error { return unix.Fstat(file.data.file.fd, &stat) })
	if err != nil {
		return source.Metadata{}, safeError(err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Size < 0 || stat.Mtim.Nsec < 0 || stat.Mtim.Nsec >= 1_000_000_000 {
		return source.Metadata{}, source.ErrInvalidSource
	}
	metadata := file.metadata
	metadata.Size = uint64(stat.Size)
	metadata.Modified = source.Timestamp{Seconds: stat.Mtim.Sec, Nanoseconds: uint32(stat.Mtim.Nsec)}
	metadata.Permissions.RawMode = uint32(stat.Mode)
	metadata.LinkCount = uint64(stat.Nlink)
	return metadata, nil
}

// OpenLocalSource открывает обычный readonly файл absolute под ctx через
// gate без обхода symlink/reparse points. Возвращает LocalFile и наблюдаемую
// metadata внутри него либо ошибку пути/прав/типа/I/O; ненулевой file даже
// при ошибке требует Close либо физического Wait владельца.
func OpenLocalSource(ctx context.Context, gate IOGate, absolute string) (*LocalFile, error) {
	if ctx == nil || gate == nil {
		return nil, ErrInvalid
	}
	path, err := source.NormalizePath("", absolute)
	if err != nil {
		return nil, err
	}
	parent, err := openStateRoot(ctx, gate, filepath.Dir(path), false, false)
	if parent == nil {
		return nil, err
	}
	result := &LocalFile{parent: parent}
	if err != nil {
		return result, err
	}
	name := filepath.Base(path)
	var before unix.Stat_t
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: parent.current.token}, func() error { return unix.Fstatat(parent.current.fd, name, &before, unix.AT_SYMLINK_NOFOLLOW) })
	if err != nil {
		return result, safeError(err)
	}
	if before.Mode&unix.S_IFMT == unix.S_IFLNK {
		return result, source.ErrSymlink
	}
	if before.Mode&unix.S_IFMT != unix.S_IFREG {
		return result, source.ErrNotRegular
	}
	file, err := openNative(ctx, gate, parent.current.fd, name, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if file != nil {
		result.data = &StateFile{gate: gate, file: file}
	}
	if err != nil {
		return result, safeError(err)
	}
	var stat unix.Stat_t
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return unix.Fstat(file.fd, &stat) })
	if err != nil {
		return result, safeError(err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return result, source.ErrNotRegular
	}
	if stat.Dev != before.Dev || stat.Ino != before.Ino {
		return result, source.ErrStaleSource
	}
	if stat.Size < 0 || stat.Mtim.Nsec < 0 || stat.Mtim.Nsec >= 1_000_000_000 {
		return result, source.ErrInvalidSource
	}
	var writable bool
	err = gate.Do(ctx, IOCall{Kind: PermissionsCall, Handle: parent.current.token}, func() error {
		accessError := unix.Faccessat(parent.current.fd, name, unix.W_OK, unix.AT_EACCESS|unix.AT_SYMLINK_NOFOLLOW)
		writable = accessError == nil
		if errors.Is(accessError, unix.EACCES) || errors.Is(accessError, unix.EPERM) || errors.Is(accessError, unix.EROFS) {
			return nil
		}
		return accessError
	})
	if err != nil {
		return result, safeError(err)
	}
	volume, err := sourceVolume(ctx, gate, file, path, uint64(stat.Dev))
	if err != nil {
		return result, err
	}
	if volume == source.VirtualVolume {
		return result, source.ErrNotRegular
	}
	system := "Linux"
	if runtime.GOOS == "darwin" {
		system = "Darwin"
	}
	result.metadata = source.Metadata{CanonicalPath: path, Identity: source.FileIdentity{System: system, VolumeID: uint64(stat.Dev), FileLow: stat.Ino}, Size: uint64(stat.Size), Modified: source.Timestamp{Seconds: stat.Mtim.Sec, Nanoseconds: uint32(stat.Mtim.Nsec)}, Regular: true, Permissions: source.Permissions{Readable: true, Writable: writable, RawMode: uint32(stat.Mode)}, Volume: volume}
	result.metadata.LinkCount = uint64(stat.Nlink)
	if err = parent.Close(ctx); err != nil {
		return result, err
	}
	result.parent = nil
	result.data.ready = true
	result.ready = true
	return result, nil
}
