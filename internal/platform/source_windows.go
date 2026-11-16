//go:build windows

package platform

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
)

// refreshLocalMetadata получает сведения об открытом файле.
func refreshLocalMetadata(ctx context.Context, file *LocalFile) (source.Metadata, error) {
	var info windows.ByHandleFileInformation
	err := file.data.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.data.file.token}, func() error {
		return windows.GetFileInformationByHandle(file.data.file.handle, &info)
	})
	if err != nil {
		return source.Metadata{}, safeError(err)
	}
	metadata := file.metadata
	metadata.Size = uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
	ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	metadata.Modified = source.Timestamp{Seconds: int64(ticks/10000000) - 11644473600, Nanoseconds: uint32(ticks%10000000) * 100}
	metadata.Permissions.RawMode = info.FileAttributes
	metadata.LinkCount = uint64(info.NumberOfLinks)
	return metadata, nil
}

// OpenLocalSource открывает файл обычным CreateFileW. Права проверяет Windows.
// Ненулевой результат, в том числе при ошибке, требует Close.
func OpenLocalSource(ctx context.Context, gate IOGate, absolute string) (*LocalFile, error) {
	path, err := source.NormalizePath("", absolute)
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		return nil, err
	}
	file := &nativeFile{handle: windows.InvalidHandle, token: token}
	err = gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
		var openErr error
		file.handle, openErr = windows.CreateFile(name, windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		return openErr
	})
	if file.handle == windows.InvalidHandle {
		gate.ReleaseFile(token)
		return nil, safeError(err)
	}
	result := &LocalFile{data: &StateFile{gate: gate, file: file}}
	if err != nil {
		return result, safeError(err)
	}
	var info windows.ByHandleFileInformation
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: token}, func() error {
		return windows.GetFileInformationByHandle(file.handle, &info)
	})
	if err != nil {
		return result, safeError(err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return result, source.ErrNotRegular
	}
	version := windowsSaveVersion(info, 1)
	result.metadata = source.Metadata{CanonicalPath: path, Identity: version.Identity, Size: version.Size,
		Modified: version.Modified, Regular: true, Permissions: source.Permissions{Readable: true, Writable: true, RawMode: info.FileAttributes},
		Volume: source.UnknownVolume, LinkCount: uint64(info.NumberOfLinks)}
	result.data.ready, result.ready = true, true
	return result, nil
}
