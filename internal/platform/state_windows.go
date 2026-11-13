//go:build windows

package platform

import (
	"context"
	"errors"
	"io"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
)

// nativeFile хранит OS handle, permit token и единственный исход попытки Close, не допускающий опасного повтора.
type nativeFile struct {
	handle         windows.Handle
	token          uint64
	closeAttempted bool
	closeError     error
}

// close закрывает handle не более одного раза; token освобождается лишь после подтверждённого успешного Close.
func (file *nativeFile) close(ctx context.Context, gate IOGate) error {
	if file.closeAttempted {
		return file.closeError
	}
	err := gate.Do(ctx, IOCall{Kind: CloseCall, Handle: file.token}, func() error { file.closeAttempted = true; return windows.CloseHandle(file.handle) })
	if file.closeAttempted {
		file.closeError = err
		if err == nil {
			gate.ReleaseFile(file.token)
		}
	}
	return err
}

// openNative резервирует файловый permit и открывает дочерний объект без следования ссылкам; partial owner сохраняется.
func openNative(ctx context.Context, gate IOGate, parent windows.Handle, path string, directory bool, mode OpenMode, sd *windows.SECURITY_DESCRIPTOR) (*nativeFile, error) {
	return openNativeAccess(ctx, gate, parent, path, directory, mode, sd, windows.FILE_GENERIC_READ)
}

// openNativeAccess задаёт требуемый read access явно. Известный путь к исходнику
// требует metadata родителей, но не их перечисления или чтения DACL.
func openNativeAccess(ctx context.Context, gate IOGate, parent windows.Handle, path string, directory bool, mode OpenMode, sd *windows.SECURITY_DESCRIPTOR, readAccess uint32) (*nativeFile, error) {
	name, err := windows.NewNTUnicodeString(path)
	if err != nil {
		return nil, ErrInvalid
	}
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		return nil, err
	}
	file := &nativeFile{handle: windows.InvalidHandle, token: token}
	oa := windows.OBJECT_ATTRIBUTES{Length: uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})), RootDirectory: parent, ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE, SecurityDescriptor: sd}
	access := readAccess
	if mode == cacheDeleteMode {
		access |= windows.DELETE
	}
	options := uint32(windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT)
	if directory {
		options |= windows.FILE_DIRECTORY_FILE
	} else {
		options |= windows.FILE_NON_DIRECTORY_FILE
		if mode != ReadOnly {
			access |= windows.FILE_GENERIC_WRITE
		}
	}
	disposition := uint32(windows.FILE_OPEN)
	if mode == OpenOrCreate {
		disposition = windows.FILE_OPEN_IF
	}
	if mode == CreateNew {
		disposition = windows.FILE_CREATE
	}
	var iosb windows.IO_STATUS_BLOCK
	err = gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
		return windows.NtCreateFile(&file.handle, access, &oa, &iosb, nil, windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, disposition, options, 0, 0)
	})
	if file.handle == 0 || file.handle == windows.InvalidHandle {
		gate.ReleaseFile(token)
		return nil, err
	}
	return file, err
}

// ntNotFound распознаёт NT исход отсутствия файла/пути, не смешивая его с AccessDenied.
func ntNotFound(err error) bool {
	var status windows.NTStatus
	return errors.As(err, &status) && (status.Errno() == windows.ERROR_FILE_NOT_FOUND || status.Errno() == windows.ERROR_PATH_NOT_FOUND)
}

// privateSD строит protected DACL только для указанного SID, с наследованием для private каталога.
func privateSD(sid *windows.SID, directory bool) (*windows.SECURITY_DESCRIPTOR, error) {
	flags := ""
	if directory {
		flags = "OICI"
	}
	return windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;" + flags + ";FA;;;" + sid.String() + ")")
}

// verifyPrivate проверяет владельца, protected DACL и единственную полно-доступную ACE того же SID.
func verifyPrivate(ctx context.Context, gate IOGate, file *nativeFile, sid *windows.SID) error {
	var sd *windows.SECURITY_DESCRIPTOR
	err := gate.Do(ctx, IOCall{Kind: PermissionsCall, Handle: file.token}, func() error {
		var err error
		sd, err = windows.GetSecurityInfo(file.handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		return err
	})
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(sid) {
		return ErrPermissions
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return ErrPermissions
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		return ErrPermissions
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err = windows.GetAce(acl, 0, &ace); err != nil {
		return err
	}
	if ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Mask != 0x001f01ff || ace.Header.AceSize < uint16(unsafe.Offsetof(windows.ACCESS_ALLOWED_ACE{}.SidStart))+8 {
		return ErrPermissions
	}
	allowed := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
	if !allowed.IsValid() || !allowed.Equals(sid) {
		return ErrPermissions
	}
	return nil
}

// Дочерние имена разрешаются NtCreateFile относительно открытого каталога.
// OBJ_DONT_REPARSE и FILE_OPEN_REPARSE_POINT запрещают обход reparse points.
type StateDir struct {
	mu      sync.Mutex
	gate    IOGate
	current *nativeFile
	owned   []*nativeFile
	user    *windows.Tokenuser
	ready   bool
}

// OpenStateRoot открывает либо создаёт private каталог absolute под ctx
// через gate, проверяя владельца/права. Возвращает StateDir либо ошибку;
// ненулевой каталог при ошибке всё равно требует Close/Wait, ссылки запрещены.
func OpenStateRoot(ctx context.Context, gate IOGate, absolute string) (*StateDir, error) {
	return openStateRoot(ctx, gate, absolute, true, true)
}

// OpenExistingStateRoot открывает существующий private каталог absolute
// под ctx через gate с проверкой прав и без следования ссылкам. Возвращает
// StateDir либо ошибку; ненулевой partial owner требует Close/Wait.
func OpenExistingStateRoot(ctx context.Context, gate IOGate, absolute string) (*StateDir, error) {
	return openStateRoot(ctx, gate, absolute, false, true)
}

// openStateRoot обходит путь по открытым directory handles; create/protected управляют созданием и private проверкой.
// Удерживается только последний каталог: NTFS отказывает в rename любого предка,
// пока под ним открыт handle, поэтому этот handle без FILE_SHARE_DELETE закрепляет
// весь путь для ReplaceFileW/MoveFileEx. Удержание каждого предка расходовало бы
// по кредиту из 16 файловых дескрипторов worker на уровень вложенности.
func openStateRoot(ctx context.Context, gate IOGate, absolute string, create, protected bool) (*StateDir, error) {
	return openDirectoryTree(ctx, gate, absolute, create, protected, windows.FILE_GENERIC_READ)
}

// openDirectoryTree обходит закреплённые каталоги с явным readAccess. Private
// State всегда использует FILE_GENERIC_READ; source не запрашивает FILE_LIST_DIRECTORY.
func openDirectoryTree(ctx context.Context, gate IOGate, absolute string, create, protected bool, readAccess uint32) (*StateDir, error) {
	if ctx == nil || gate == nil {
		return nil, ErrInvalid
	}
	path, err := source.NormalizePath("", absolute)
	if err != nil {
		return nil, ErrInvalid
	}
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' || protected && path == volume+`\` {
		return nil, ErrInvalid
	}
	dir := &StateDir{gate: gate}
	parent, err := openNativeAccess(ctx, gate, 0, `\??\`+volume+`\`, true, ReadOnly, nil, readAccess)
	if parent != nil {
		dir.current = parent
		dir.owned = append(dir.owned, parent)
	}
	if err != nil {
		if parent == nil {
			return nil, safeError(err)
		}
		return dir, safeError(err)
	}
	err = gate.Do(ctx, IOCall{Kind: PermissionsCall, Handle: parent.token}, func() error {
		var err error
		dir.user, err = windows.GetCurrentProcessToken().GetTokenUser()
		return err
	})
	if err != nil {
		return dir, safeError(err)
	}
	sd, err := privateSD(dir.user.User.Sid, true)
	if err != nil {
		return dir, safeError(err)
	}
	var parts []string
	if path != volume+`\` {
		parts = strings.Split(strings.TrimPrefix(path, volume+`\`), `\`)
	}
	for i, part := range parts {
		child, openError := openNativeAccess(ctx, gate, parent.handle, part, true, ReadOnly, nil, readAccess)
		if ntNotFound(openError) && child == nil && create {
			child, openError = openNative(ctx, gate, parent.handle, part, true, CreateNew, sd)
		}
		if child != nil {
			dir.owned = append(dir.owned, child)
		}
		if openError != nil {
			return dir, safeError(openError)
		}
		var info windows.ByHandleFileInformation
		err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: child.token}, func() error { return windows.GetFileInformationByHandle(child.handle, &info) })
		if err != nil {
			return dir, safeError(err)
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return dir, ErrPermissions
		}
		if protected && i == len(parts)-1 {
			if err = verifyPrivate(ctx, gate, child, dir.user.User.Sid); err != nil {
				return dir, safeError(err)
			}
		}
		if err = parent.close(ctx, gate); err != nil {
			return dir, safeError(err)
		}
		dir.owned = dir.owned[1:]
		parent = child
		dir.current = child
	}
	dir.ready = true
	return dir, nil
}

// Flush требует GENERIC_WRITE. Отдельный directory handle проверяется по
// identity; ошибка ОС не превращается в подтверждение durable имени.
func (dir *StateDir) Sync(ctx context.Context) (failure error) {
	return dir.syncDirectory(ctx, false)
}

// syncDirectory закрепляет каталог через writable verified handle; publication
// добавляет durable evidence одной scoped публикации без вложенного gate.
func (dir *StateDir) syncDirectory(ctx context.Context, publication bool) (failure error) {
	if ctx == nil {
		return ErrInvalid
	}
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if !dir.ready || dir.current == nil {
		return ErrClosed
	}
	var current windows.ByHandleFileInformation
	if err := dir.gate.Do(ctx, IOCall{Kind: StatCall, Handle: dir.current.token}, func() error { return windows.GetFileInformationByHandle(dir.current.handle, &current) }); err != nil {
		return safeError(err)
	}
	name := make([]uint16, 32768)
	var size uint32
	if err := dir.gate.Do(ctx, IOCall{Kind: StatCall, Handle: dir.current.token}, func() error {
		var err error
		size, err = windows.GetFinalPathNameByHandle(dir.current.handle, &name[0], uint32(len(name)), 1)
		return err
	}); err != nil {
		return safeError(err)
	}
	if size == 0 || size >= uint32(len(name)) {
		return ErrInvalid
	}
	token, err := dir.gate.AcquireFile(ctx)
	if err != nil {
		return err
	}
	file := &nativeFile{handle: windows.InvalidHandle, token: token}
	err = dir.gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
		var err error
		file.handle, err = windows.CreateFile(&name[0], windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		return err
	})
	if file.handle == windows.InvalidHandle || file.handle == 0 {
		dir.gate.ReleaseFile(token)
		return safeError(err)
	}
	dir.owned = append(dir.owned, file)
	defer func() {
		closeError := file.close(ctx, dir.gate)
		if closeError == nil {
			dir.owned = dir.owned[:len(dir.owned)-1]
		}
		failure = safeError(errors.Join(failure, closeError))
	}()
	if err != nil {
		return safeError(err)
	}
	var actual windows.ByHandleFileInformation
	err = dir.gate.Do(ctx, IOCall{Kind: StatCall, Handle: token}, func() error { return windows.GetFileInformationByHandle(file.handle, &actual) })
	if err != nil {
		return safeError(err)
	}
	if actual.VolumeSerialNumber != current.VolumeSerialNumber || actual.FileIndexHigh != current.FileIndexHigh || actual.FileIndexLow != current.FileIndexLow || actual.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || actual.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return ErrPermissions
	}
	err = dir.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: token, ConfirmsDurability: publication}, func() error { return windows.FlushFileBuffers(file.handle) })
	return safeError(err)
}

// Close запрещает обращения к dir и закрывает все принадлежащие handles
// под ctx. Возвращает объединённые ошибки; неподтверждённый Close сохраняет
// permit до физического Wait worker, слепой повтор системного Close запрещён.
func (dir *StateDir) Close(ctx context.Context) error {
	dir.mu.Lock()
	defer dir.mu.Unlock()
	dir.ready = false
	var failures []error
	for _, file := range dir.owned {
		if err := file.close(ctx, dir.gate); err != nil {
			failures = append(failures, err)
		}
	}
	return safeError(errors.Join(failures...))
}

// queryVolume вызывает фиксированный системный NtQueryVolumeInformationFile для открытого тома.
var queryVolume = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryVolumeInformationFile")

// fullVolumeSize повторяет FILE_FS_FULL_SIZE_INFORMATION: units и размеры секторов переводятся с проверкой переполнения.
type fullVolumeSize struct {
	Total, CallerAvailable, ActualAvailable int64
	SectorsPerUnit, BytesPerSector          uint32
}

// Space измеряет доступные пользователю и полные байты тома dir под ctx.
// Возвращает DiskSpace с временем наблюдения либо ошибку I/O/счётчиков/
// ErrClosed; оценка не гарантирует последующую запись.
func (dir *StateDir) Space(ctx context.Context) (DiskSpace, error) {
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if !dir.ready {
		return DiskSpace{}, ErrClosed
	}
	var size fullVolumeSize
	var iosb windows.IO_STATUS_BLOCK
	err := dir.gate.Do(ctx, IOCall{Kind: SpaceCall, Handle: dir.current.token}, func() error {
		status, _, _ := queryVolume.Call(uintptr(dir.current.handle), uintptr(unsafe.Pointer(&iosb)), uintptr(unsafe.Pointer(&size)), unsafe.Sizeof(size), 7)
		if int32(status) < 0 {
			return windows.NTStatus(status)
		}
		return nil
	})
	if err != nil {
		return DiskSpace{}, safeError(err)
	}
	unit := uint64(size.SectorsPerUnit) * uint64(size.BytesPerSector)
	if unit == 0 || size.Total < 0 || size.CallerAvailable < 0 || size.CallerAvailable > size.Total || uint64(size.Total) > math.MaxUint64/unit {
		return DiskSpace{}, ErrInvalid
	}
	return DiskSpace{AvailableBytes: uint64(size.CallerAvailable) * unit, CapacityBytes: uint64(size.Total) * unit, ObservedAt: time.Now()}, nil
}

// StateFile владеет native file/gate. Mutex сериализует I/O; ready
// запрещает обращения после закрытия, writable задаёт права capability.
type StateFile struct {
	mu              sync.Mutex
	gate            IOGate
	file            *nativeFile
	ready, writable bool
}

// OpenObject открывает private name относительно dir в mode под ctx,
// проверяя обычный файл, единственную ссылку и private права. Возвращает
// StateFile либо ошибку; ненулевой partial owner требует Close/Wait.
// CreateNew исключает перезапись существующего имени.
func (dir *StateDir) OpenObject(ctx context.Context, name ObjectName, mode OpenMode) (*StateFile, error) {
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if name.Validate() != nil || mode > OpenOrCreate {
		return nil, ErrInvalid
	}
	if !dir.ready {
		return nil, ErrClosed
	}
	sd, err := privateSD(dir.user.User.Sid, false)
	if err != nil {
		return nil, safeError(err)
	}
	file, err := openNative(ctx, dir.gate, dir.current.handle, objectFilename(name), false, mode, sd)
	if file == nil {
		return nil, safeError(err)
	}
	result := &StateFile{gate: dir.gate, file: file, writable: mode != ReadOnly}
	if err != nil {
		return result, safeError(err)
	}
	var info windows.ByHandleFileInformation
	err = dir.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return windows.GetFileInformationByHandle(file.handle, &info) })
	if err != nil {
		return result, safeError(err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 || info.NumberOfLinks != 1 {
		return result, ErrPermissions
	}
	if err = verifyPrivate(ctx, dir.gate, file, dir.user.User.Sid); err != nil {
		return result, safeError(err)
	}
	result.ready = true
	return result, nil
}

// ReadAt читает под ctx в data по byte offset файла, до 256 КиБ.
// Возвращает число байтов и ошибку I/O/EOF либо ErrInvalid/ErrClosed;
// не сужает координату и не удерживает data после возврата.
func (file *StateFile) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return 0, ErrClosed
	}
	if !validTransfer(data, offset) {
		return 0, ErrInvalid
	}
	if len(data) == 0 {
		return 0, nil
	}
	var n uint32
	position := windows.Overlapped{Offset: uint32(offset), OffsetHigh: uint32(uint64(offset) >> 32)}
	err := file.gate.Do(ctx, IOCall{Kind: ReadCall, Handle: file.file.token, Bytes: uint32(len(data))}, func() error { return windows.ReadFile(file.file.handle, data, &n, &position) })
	if errors.Is(err, windows.ERROR_HANDLE_EOF) || err == nil && int(n) < len(data) {
		err = io.EOF
	}
	return int(n), safeError(err)
}

// WriteAt пишет data под ctx по byte offset writable файла, до 256 КиБ.
// Возвращает число байтов и ошибку, включая short write; readonly/неверный
// диапазон отклоняется. Успех записи ещё не подтверждает Sync.
func (file *StateFile) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return 0, ErrClosed
	}
	if !file.writable || !validTransfer(data, offset) {
		return 0, ErrInvalid
	}
	if len(data) == 0 {
		return 0, nil
	}
	var n uint32
	position := windows.Overlapped{Offset: uint32(offset), OffsetHigh: uint32(uint64(offset) >> 32)}
	err := file.gate.Do(ctx, IOCall{Kind: WriteCall, Handle: file.file.token, Bytes: uint32(len(data))}, func() error { return windows.WriteFile(file.file.handle, data, &n, &position) })
	if err == nil && int(n) != len(data) {
		err = io.ErrShortWrite
	}
	return int(n), safeError(err)
}

// Sync подтверждает содержимое file под ctx через gate и возвращает
// ошибку ОС/ErrClosed. Устойчивость имени требует отдельного directory barrier.
func (file *StateFile) Sync(ctx context.Context) error {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return ErrClosed
	}
	return safeError(file.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: file.file.token}, func() error { return windows.FlushFileBuffers(file.file.handle) }))
}

// Size возвращает текущую длину file в байтах под ctx либо ошибку I/O/
// ErrClosed/ErrInvalid для недопустимого размера; текст не читается.
func (file *StateFile) Size(ctx context.Context) (uint64, error) {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return 0, ErrClosed
	}
	var info windows.ByHandleFileInformation
	err := file.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.file.token}, func() error { return windows.GetFileInformationByHandle(file.file.handle, &info) })
	if err != nil {
		return 0, safeError(err)
	}
	return uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow), nil
}

// Close запрещает новые обращения к file и подтверждает однократный Close
// под ctx. Возвращает безопасную ошибку; при неопределённом исходе permit
// сохраняется до Wait физического worker, а не освобождается по Cancel.
func (file *StateFile) Close(ctx context.Context) error {
	file.mu.Lock()
	defer file.mu.Unlock()
	file.ready = false
	return safeError(file.file.close(ctx, file.gate))
}
