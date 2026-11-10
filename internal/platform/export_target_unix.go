//go:build linux || darwin

package platform

import (
	"context"
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
	"math"
	"path/filepath"
)

// OpenNativeExportTarget открывает destination для no-clobber экспорта через gate.
// exportID ненулевой; expected=nil создаёт новый private каталог/temp. При resume
// expected фиксирует три identities; publication допускает уже переименованный temp.
// ctx ограничивает syscalls. Возвращает capability либо ошибку; ненулевой результат
// нужно Close даже вместе с ошибкой. Конструктор не перезаписывает назначение.
func OpenNativeExportTarget(ctx context.Context, gate IOGate, destination string, exportID uint64, expected *ExportTargetEvidence, publication bool) (NativeExportTarget, error) {
	if ctx == nil || gate == nil || exportID == 0 || expected == nil && publication {
		return nil, ErrInvalid
	}
	path, err := source.NormalizePath("", destination)
	if err != nil {
		return nil, err
	}
	transactionName := fmt.Sprintf(".uniedit-export-%016x", exportID)
	if filepath.Base(path) == transactionName || filepath.Base(path) == "/" {
		return nil, ErrInvalid
	}
	if expected != nil && (expected.Directory.Validate() != nil || expected.TransactionDirectory.Validate() != nil || expected.Temp.Validate() != nil || expected.Bytes > math.MaxInt64 || expected.SHA256 == [32]byte{}) {
		return nil, ErrExportTargetConflict
	}
	parent, err := openStateRoot(ctx, gate, filepath.Dir(path), false, false)
	if parent == nil {
		return nil, err
	}
	b := &nativeExportTarget{gate: gate, parent: parent, destination: path, physicalDirectory: filepath.Dir(path), transactionName: transactionName, publication: publication}
	if err != nil {
		return b, err
	}
	stat, err := b.statRaw(ctx, parent.current)
	if err != nil {
		return b, err
	}
	volume, err := sourceVolume(ctx, gate, parent.current, b.physicalDirectory, uint64(stat.Dev))
	if err != nil {
		return b, err
	}
	if volume != source.Ext4 && volume != source.Btrfs && volume != source.APFS {
		return b, ErrSaveAsRequired
	}
	b.evidence.Directory = saveIdentity(stat)
	if expected != nil {
		if b.evidence.Directory != expected.Directory {
			return b, ErrExportTargetConflict
		}
		b.evidence = *expected
	} else {
		if err = b.call(ctx, MkdirCall, parent.current, func() error { return unix.Mkdirat(parent.current.fd, transactionName, 0700) }); err != nil {
			return b, err
		}
	}
	transaction, err := openNative(ctx, gate, parent.current.fd, transactionName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if transaction != nil {
		b.transaction = &StateDir{gate: gate, current: transaction, owned: []*nativeFile{transaction}}
	}
	if err != nil {
		if publication && errors.Is(err, unix.ENOENT) {
			b.ready = true
			return b, nil
		}
		return b, err
	}
	stat, err = b.statRaw(ctx, transaction)
	if err != nil {
		return b, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Uid != uint32(unix.Geteuid()) || stat.Mode&07777 != 0700 {
		return b, ErrPermissions
	}
	if expected != nil && saveIdentity(stat) != expected.TransactionDirectory {
		return b, ErrExportTargetConflict
	}
	b.evidence.TransactionDirectory = saveIdentity(stat)
	b.transaction.ready = true
	if err = b.initLease(ctx, exportID, expected == nil); err != nil {
		return b, err
	}
	mode := unix.O_RDWR | unix.O_NONBLOCK
	if expected == nil {
		mode |= unix.O_CREAT | unix.O_EXCL
	}
	file, err := openNative(ctx, gate, transaction.fd, "output.tmp", mode, 0600)
	if file != nil {
		b.owned = append(b.owned, file)
		b.file = &StateFile{gate: gate, file: file, writable: true}
	}
	if err != nil {
		if publication && errors.Is(err, unix.ENOENT) {
			b.ready = true
			return b, nil
		}
		return b, err
	}
	stat, err = b.statRaw(ctx, file)
	if err != nil {
		return b, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(unix.Geteuid()) || stat.Mode&07777 != 0600 || stat.Size < 0 || stat.Nlink != 1 && !(publication && stat.Nlink == 2) {
		return b, ErrPermissions
	}
	if expected != nil && saveIdentity(stat) != expected.Temp {
		return b, ErrExportTargetConflict
	}
	b.evidence.Temp = saveIdentity(stat)
	b.file.ready = true
	b.ready = true
	return b, nil
}

// stat получает identity открытого объекта без разрешения имени.
func (b *nativeExportTarget) statRaw(ctx context.Context, file *nativeFile) (unix.Stat_t, error) {
	var stat unix.Stat_t
	err := b.call(ctx, StatCall, file, func() error { return unix.Fstat(file.fd, &stat) })
	return stat, err
}

// statName не следует символьной ссылке в parent namespace.
func (b *nativeExportTarget) statNameRaw(ctx context.Context, parent *StateDir, name string) (unix.Stat_t, error) {
	var stat unix.Stat_t
	if parent == nil || !parent.ready {
		return stat, ErrClosed
	}
	err := b.call(ctx, StatCall, parent.current, func() error { return unix.Fstatat(parent.current.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) })
	return stat, err
}

// openRead удерживает inspection fd до Close даже при отмене/ошибке проверки.
func (b *nativeExportTarget) openRead(ctx context.Context, parent *StateDir, name string) (*StateFile, error) {
	if parent == nil || !parent.ready {
		return nil, ErrClosed
	}
	file, err := openNative(ctx, b.gate, parent.current.fd, name, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if file == nil {
		return nil, err
	}
	b.owned = append(b.owned, file)
	return &StateFile{gate: b.gate, file: file, ready: err == nil}, err
}

// openSync открывает leaf для fsync; POSIX fsync допускает fd только для чтения.
func (b *nativeExportTarget) openSync(ctx context.Context, parent *StateDir, name string) (*StateFile, error) {
	return b.openRead(ctx, parent, name)
}

// exportTargetNode переводит stat в общие identity/permissions без дополнительных вызовов.
func exportTargetNode(stat unix.Stat_t) exportTargetInfo {
	directory := stat.Mode&unix.S_IFMT == unix.S_IFDIR
	regular := stat.Mode&unix.S_IFMT == unix.S_IFREG
	mode := uint32(0600)
	if directory {
		mode = 0700
	}
	return exportTargetInfo{identity: saveIdentity(stat), bytes: stat.Size, links: uint64(stat.Nlink), directory: directory, regular: regular, private: stat.Uid == uint32(unix.Geteuid()) && uint32(stat.Mode)&07777 == mode}
}

// stat получает общие свойства открытого handle под gate.
func (b *nativeExportTarget) stat(ctx context.Context, file *nativeFile) (exportTargetInfo, error) {
	stat, err := b.statRaw(ctx, file)
	return exportTargetNode(stat), err
}

// statName не следует ссылкам и сохраняет принадлежность каталогу.
func (b *nativeExportTarget) statName(ctx context.Context, parent *StateDir, name string) (exportTargetInfo, error) {
	stat, err := b.statNameRaw(ctx, parent, name)
	return exportTargetNode(stat), err
}

// exportTargetNotFound отличает доказанное отсутствие имени от любого I/O отказа.
func exportTargetNotFound(err error) bool { return errors.Is(err, unix.ENOENT) }

// exportTargetExists распознаёт no-clobber конфликт Linkat.
func exportTargetExists(err error) bool { return errors.Is(err, unix.EEXIST) }

// linkTemp выполняет единственный no-clobber syscall под publication permit.
func (b *nativeExportTarget) linkTemp(ctx context.Context) (attempted, published bool, err error) {
	err = b.gate.Do(ctx, IOCall{Kind: LinkCall, Handle: b.parent.current.token, Publishing: true}, func() error {
		attempted = true
		b.attempted = true
		result := unix.Linkat(b.transaction.current.fd, "output.tmp", b.parent.current.fd, filepath.Base(b.destination), 0)
		published = result == nil
		return result
	})
	return
}

// removeTemp удаляет только имя внутри собственного private каталога.
func (b *nativeExportTarget) removeTemp(ctx context.Context) error {
	return b.call(ctx, UnlinkCall, b.transaction.current, func() error { return unix.Unlinkat(b.transaction.current.fd, "output.tmp", 0) })
}

// removeTransaction удаляет только пустой проверенный каталог, без рекурсии.
func (b *nativeExportTarget) removeTransaction(ctx context.Context) error {
	return b.call(ctx, UnlinkCall, b.parent.current, func() error { return unix.Unlinkat(b.parent.current.fd, b.transactionName, unix.AT_REMOVEDIR) })
}

// removeLease удаляет только доказанный private lock-файл после Close handle.
func (b *nativeExportTarget) removeLease(ctx context.Context) error {
	stat, err := b.statName(ctx, b.transaction, objectFilename(b.leaseName))
	if err != nil {
		return err
	}
	if !stat.private || !stat.regular || stat.links != 1 || stat.identity != b.leaseIdentity {
		return ErrExportTargetConflict
	}
	return b.call(ctx, UnlinkCall, b.transaction.current, func() error { return unix.Unlinkat(b.transaction.current.fd, objectFilename(b.leaseName), 0) })
}
