//go:build linux || darwin

package platform

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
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

// OpenLocalSource открывает файл обычным open. Права проверяет ОС.
// Ненулевой результат, в том числе при ошибке, требует Close.
func OpenLocalSource(ctx context.Context, gate IOGate, absolute string) (*LocalFile, error) {
	path, err := source.NormalizePath("", absolute)
	if err != nil {
		return nil, err
	}
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		return nil, err
	}
	file := &nativeFile{fd: -1, token: token}
	err = gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
		var openErr error
		file.fd, openErr = unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		return openErr
	})
	if file.fd < 0 {
		gate.ReleaseFile(token)
		return nil, safeError(err)
	}
	result := &LocalFile{data: &StateFile{gate: gate, file: file}}
	if err != nil {
		return result, safeError(err)
	}
	var stat unix.Stat_t
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: token}, func() error { return unix.Fstat(file.fd, &stat) })
	if err != nil {
		return result, safeError(err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return result, source.ErrNotRegular
	}
	system := "Linux"
	if runtime.GOOS == "darwin" {
		system = "Darwin"
	}
	result.metadata = source.Metadata{CanonicalPath: path,
		Identity: source.FileIdentity{System: system, VolumeID: uint64(stat.Dev), FileLow: stat.Ino},
		Size:     uint64(stat.Size), Modified: source.Timestamp{Seconds: stat.Mtim.Sec, Nanoseconds: uint32(stat.Mtim.Nsec)},
		Regular: true, Permissions: source.Permissions{Readable: true, Writable: true, RawMode: uint32(stat.Mode)},
		Volume: source.UnknownVolume, LinkCount: uint64(stat.Nlink)}
	result.data.ready, result.ready = true, true
	return result, nil
}
