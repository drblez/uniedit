//go:build windows

package platform

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
	"path/filepath"
	"strings"
	"unsafe"
)

// openUserFile открывает дочерний NT handle без reparse, резервируя permit; writable нужен только для явной проверки прав.
func openUserFile(ctx context.Context, gate IOGate, parent windows.Handle, name string, writable bool) (*nativeFile, error) {
	unicode, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, ErrInvalid
	}
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		return nil, err
	}
	file := &nativeFile{handle: windows.InvalidHandle, token: token}
	oa := windows.OBJECT_ATTRIBUTES{Length: uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})), RootDirectory: parent, ObjectName: unicode, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE}
	access := uint32(windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	if writable {
		access |= windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_ATTRIBUTES
	}
	var iosb windows.IO_STATUS_BLOCK
	err = gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
		return windows.NtCreateFile(&file.handle, access, &oa, &iosb, nil, windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	})
	if file.handle == 0 || file.handle == windows.InvalidHandle {
		gate.ReleaseFile(token)
		return nil, err
	}
	return file, err
}

// refreshLocalMetadata наблюдает размер, mtime, права и число ссылок того же открытого readonly handle.
func refreshLocalMetadata(ctx context.Context, file *LocalFile) (source.Metadata, error) {
	var info windows.ByHandleFileInformation
	err := file.data.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.data.file.token}, func() error { return windows.GetFileInformationByHandle(file.data.file.handle, &info) })
	if err != nil {
		return source.Metadata{}, safeError(err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return source.Metadata{}, source.ErrNotRegular
	}
	metadata := file.metadata
	metadata.Size = uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
	ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	metadata.Modified = source.Timestamp{Seconds: int64(ticks/10000000) - 11644473600, Nanoseconds: uint32(ticks%10000000) * 100}
	metadata.Permissions.RawMode = info.FileAttributes
	metadata.LinkCount = uint64(info.NumberOfLinks)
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
	// Именованные потоки/Win32 device namespace не являются обычным text-file profile.
	volume := filepath.VolumeName(path)
	if strings.Contains(strings.TrimPrefix(path, volume), ":") {
		return nil, source.ErrInvalidPath
	}
	// Открытие известного файла не требует разрешения просматривать список
	// файлов каталога. Служебный State использует отдельный строгий профиль.
	parent, err := openDirectoryTree(ctx, gate, filepath.Dir(path), false, false, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if parent == nil {
		return nil, err
	}
	result := &LocalFile{parent: parent}
	if err != nil {
		return result, err
	}
	file, err := openUserFile(ctx, gate, parent.current.handle, filepath.Base(path), false)
	if file != nil {
		result.data = &StateFile{gate: gate, file: file}
	}
	if err != nil {
		return result, safeError(err)
	}
	var kind uint32
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { var err error; kind, err = windows.GetFileType(file.handle); return err })
	if err != nil {
		return result, safeError(err)
	}
	if kind != windows.FILE_TYPE_DISK {
		return result, source.ErrNotRegular
	}
	var info windows.ByHandleFileInformation
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return windows.GetFileInformationByHandle(file.handle, &info) })
	if err != nil {
		return result, safeError(err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return result, source.ErrNotRegular
	}
	var filesystem [256]uint16
	var flags uint32
	err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error {
		return windows.GetVolumeInformationByHandle(file.handle, nil, 0, nil, nil, &flags, &filesystem[0], uint32(len(filesystem)))
	})
	if err != nil {
		return result, safeError(err)
	}
	volumeType := source.UnknownVolume
	if windows.UTF16ToString(filesystem[:]) == "NTFS" {
		volumeType = source.NTFS
	}
	writeable := false
	probe, probeError := openUserFile(ctx, gate, parent.current.handle, filepath.Base(path), true)
	if probe != nil {
		var other windows.ByHandleFileInformation
		if probeError == nil {
			probeError = gate.Do(ctx, IOCall{Kind: StatCall, Handle: probe.token}, func() error { return windows.GetFileInformationByHandle(probe.handle, &other) })
		}
		writeable = probeError == nil && other.VolumeSerialNumber == info.VolumeSerialNumber && other.FileIndexHigh == info.FileIndexHigh && other.FileIndexLow == info.FileIndexLow
		if err = probe.close(ctx, gate); err != nil {
			return result, safeError(err)
		}
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	result.metadata = source.Metadata{CanonicalPath: path, Identity: source.FileIdentity{System: "Windows", VolumeID: uint64(info.VolumeSerialNumber), FileLow: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}, Size: uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow), Modified: source.Timestamp{Seconds: int64(ticks/10000000) - 11644473600, Nanoseconds: uint32(ticks%10000000) * 100}, Regular: true, Permissions: source.Permissions{Readable: true, Writable: writeable && info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY == 0, RawMode: info.FileAttributes}, Volume: volumeType}
	result.metadata.LinkCount = uint64(info.NumberOfLinks)
	if err = parent.Close(ctx); err != nil {
		return result, err
	}
	result.parent = nil
	result.data.ready = true
	result.ready = true
	return result, nil
}
