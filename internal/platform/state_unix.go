//go:build linux || darwin

package platform

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
)

// nativeFile хранит OS handle, permit token и единственный исход попытки Close, не допускающий опасного повтора.
type nativeFile struct {
	fd             int
	token          uint64
	closeAttempted bool
	closeError     error
}

// close закрывает handle не более одного раза; token освобождается лишь после подтверждённого успешного Close.
func (file *nativeFile) close(ctx context.Context, gate IOGate) error {
	if file.closeAttempted {
		return file.closeError
	}
	err := gate.Do(ctx, IOCall{Kind: CloseCall, Handle: file.token}, func() error {
		file.closeAttempted = true
		return unix.Close(file.fd)
	})
	if file.closeAttempted {
		file.closeError = err
		if err == nil {
			gate.ReleaseFile(file.token)
		}
	}
	return err
}

// openNative резервирует файловый permit и открывает дочерний объект без следования ссылкам; partial owner сохраняется.
func openNative(ctx context.Context, gate IOGate, parent int, path string, flags int, mode uint32) (*nativeFile, error) {
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		return nil, err
	}
	file := &nativeFile{fd: -1, token: token}
	err = gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
		fd, callError := unix.Openat(parent, path, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW, mode)
		if callError == nil {
			file.fd = fd
		}
		return callError
	})
	if file.fd < 0 {
		gate.ReleaseFile(token)
		return nil, err
	}
	return file, err
}

// StateDir удерживает capability каталога: последующие обращения — через openat,
// а не повторное разрешение абсолютного пути. Ненулевой результат вместе с ошибкой
// сохраняет владельца открытых файлов; Close обязателен и в этом случае.
type StateDir struct {
	mu      sync.Mutex
	gate    IOGate
	current *nativeFile
	owned   []*nativeFile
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
func openStateRoot(ctx context.Context, gate IOGate, absolute string, create, protected bool) (*StateDir, error) {
	if ctx == nil || gate == nil {
		return nil, ErrInvalid
	}
	path, err := source.NormalizePath("", absolute)
	if err != nil || protected && path == "/" {
		return nil, ErrInvalid
	}
	dir := &StateDir{gate: gate}
	parent, err := openNative(ctx, gate, unix.AT_FDCWD, "/", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if parent != nil {
		dir.owned = append(dir.owned, parent)
		dir.current = parent
	}
	if err != nil {
		if parent == nil {
			return nil, safeError(err)
		}
		return dir, safeError(err)
	}
	var parts []string
	if path != "/" {
		parts = strings.Split(strings.TrimPrefix(path, "/"), "/")
	}
	for i, part := range parts {
		child, openError := openNative(ctx, gate, parent.fd, part, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if errors.Is(openError, unix.ENOENT) && child == nil && create {
			if err = gate.Do(ctx, IOCall{Kind: MkdirCall, Handle: parent.token}, func() error { return unix.Mkdirat(parent.fd, part, 0700) }); err != nil {
				return dir, safeError(err)
			}
			child, openError = openNative(ctx, gate, parent.fd, part, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		}
		if child != nil {
			dir.owned = append(dir.owned, child)
		}
		if openError != nil {
			return dir, safeError(openError)
		}
		var stat unix.Stat_t
		if err = gate.Do(ctx, IOCall{Kind: StatCall, Handle: child.token}, func() error { return unix.Fstat(child.fd, &stat) }); err != nil {
			return dir, safeError(err)
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			return dir, ErrPermissions
		}
		if protected && i == len(parts)-1 && (stat.Uid != uint32(unix.Geteuid()) || stat.Mode&07777 != 0700) {
			return dir, ErrPermissions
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

// Sync подтверждает имена dir под ctx через SyncBarrier(false).
// Возвращает ошибку I/O/ErrClosed; публикационная barrier задаётся отдельно.
func (dir *StateDir) Sync(ctx context.Context) error {
	return dir.syncDirectory(ctx, false)
}

// syncDirectory подтверждает имена; publication помечает durable барьер только
// для ранее проверенной scoped публикации Save/Export, без вложенного gate.
func (dir *StateDir) syncDirectory(ctx context.Context, publication bool) error {
	if ctx == nil {
		return ErrInvalid
	}
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if !dir.ready || dir.current == nil {
		return ErrClosed
	}
	return safeError(dir.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: dir.current.token, ConfirmsDurability: publication}, func() error { return unix.Fsync(dir.current.fd) }))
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

// Space измеряет доступные пользователю и полные байты тома dir под ctx.
// Возвращает DiskSpace с временем наблюдения либо ошибку I/O/счётчиков/
// ErrClosed; оценка не гарантирует последующую запись.
func (dir *StateDir) Space(ctx context.Context) (DiskSpace, error) {
	dir.mu.Lock()
	defer dir.mu.Unlock()
	if !dir.ready {
		return DiskSpace{}, ErrClosed
	}
	var stat unix.Statfs_t
	err := dir.gate.Do(ctx, IOCall{Kind: SpaceCall, Handle: dir.current.token}, func() error { return unix.Fstatfs(dir.current.fd, &stat) })
	if err != nil {
		return DiskSpace{}, safeError(err)
	}
	if stat.Bsize <= 0 || uint64(stat.Blocks) > math.MaxUint64/uint64(stat.Bsize) || uint64(stat.Bavail) > uint64(stat.Blocks) {
		return DiskSpace{}, ErrInvalid
	}
	return DiskSpace{AvailableBytes: uint64(stat.Bavail) * uint64(stat.Bsize), CapacityBytes: uint64(stat.Blocks) * uint64(stat.Bsize), ObservedAt: time.Now()}, nil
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
	flags := unix.O_RDONLY
	if mode != ReadOnly {
		flags = unix.O_RDWR
	}
	if mode == OpenOrCreate {
		flags |= unix.O_CREAT
	}
	if mode == CreateNew {
		flags |= unix.O_CREAT | unix.O_EXCL
	}
	// O_NONBLOCK не даёт подставленному FIFO заблокировать Open до Fstat.
	file, err := openNative(ctx, dir.gate, dir.current.fd, objectFilename(name), flags|unix.O_NONBLOCK, 0600)
	if file == nil {
		return nil, safeError(err)
	}
	result := &StateFile{gate: dir.gate, file: file, writable: mode != ReadOnly}
	if err != nil {
		return result, safeError(err)
	}
	var stat unix.Stat_t
	err = dir.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return unix.Fstat(file.fd, &stat) })
	if err != nil {
		return result, safeError(err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(unix.Geteuid()) || stat.Mode&07777 != 0600 || stat.Nlink != 1 {
		return result, ErrPermissions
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
	var n int
	err := file.gate.Do(ctx, IOCall{Kind: ReadCall, Handle: file.file.token, Bytes: uint32(len(data))}, func() error { var err error; n, err = unix.Pread(file.file.fd, data, offset); return err })
	if err == nil && n < len(data) {
		err = io.EOF
	}
	return n, safeError(err)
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
	var n int
	err := file.gate.Do(ctx, IOCall{Kind: WriteCall, Handle: file.file.token, Bytes: uint32(len(data))}, func() error { var err error; n, err = unix.Pwrite(file.file.fd, data, offset); return err })
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return n, safeError(err)
}

// Sync подтверждает содержимое file под ctx через gate и возвращает
// ошибку ОС/ErrClosed. Устойчивость имени требует отдельного directory barrier.
func (file *StateFile) Sync(ctx context.Context) error {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return ErrClosed
	}
	return safeError(file.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: file.file.token}, func() error { return unix.Fsync(file.file.fd) }))
}

// Size возвращает текущую длину file в байтах под ctx либо ошибку I/O/
// ErrClosed/ErrInvalid для недопустимого размера; текст не читается.
func (file *StateFile) Size(ctx context.Context) (uint64, error) {
	file.mu.Lock()
	defer file.mu.Unlock()
	if !file.ready {
		return 0, ErrClosed
	}
	var stat unix.Stat_t
	err := file.gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.file.token}, func() error { return unix.Fstat(file.file.fd, &stat) })
	if err != nil {
		return 0, safeError(err)
	}
	if stat.Size < 0 {
		return 0, ErrInvalid
	}
	return uint64(stat.Size), nil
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
