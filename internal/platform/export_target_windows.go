//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
)

// OpenNativeExportTarget открывает destination для no-clobber экспорта через gate.
// ctx ограничивает syscalls; exportID ненулевой. expected=nil создаёт private
// участников, expected фиксирует identities для resume. publication разрешает
// отсутствие temp только для обследования опубликованного вывода. Возвращает
// capability либо ошибку; ненулевую capability нужно Close даже при ошибке.
func OpenNativeExportTarget(ctx context.Context, gate IOGate, destination string, exportID uint64, expected *ExportTargetEvidence, publication bool) (NativeExportTarget, error) {
	if ctx == nil || gate == nil || exportID == 0 || expected == nil && publication {
		return nil, ErrInvalid
	}
	path, err := source.NormalizePath("", destination)
	if err != nil {
		return nil, err
	}
	if strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		return nil, source.ErrInvalidPath
	}
	transactionName := fmt.Sprintf(".uniedit-export-%016x", exportID)
	if strings.EqualFold(filepath.Base(path), transactionName) || filepath.Base(path) == `\` {
		return nil, ErrInvalid
	}
	if expected != nil && (expected.Directory.Validate() != nil || expected.TransactionDirectory.Validate() != nil || expected.Temp.Validate() != nil || expected.Bytes > math.MaxInt64 || expected.SHA256 == [32]byte{}) {
		return nil, ErrExportTargetConflict
	}
	parent, err := openStateRoot(ctx, gate, filepath.Dir(path), false, false)
	if parent == nil {
		return nil, err
	}
	b := &nativeExportTarget{gate: gate, parent: parent, destination: path, transactionName: transactionName, publication: publication}
	if err != nil {
		return b, err
	}
	var fs [256]uint16
	var flags uint32
	if err = b.call(ctx, StatCall, parent.current, func() error {
		return windows.GetVolumeInformationByHandle(parent.current.handle, nil, 0, nil, nil, &flags, &fs[0], uint32(len(fs)))
	}); err != nil {
		return b, err
	}
	if windows.UTF16ToString(fs[:]) != "NTFS" || flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return b, ErrSaveAsRequired
	}
	var count uint32
	physical := make([]uint16, 32768)
	if err = b.call(ctx, StatCall, parent.current, func() error {
		var err error
		count, err = windows.GetFinalPathNameByHandle(parent.current.handle, &physical[0], uint32(len(physical)), 1)
		return err
	}); err != nil {
		return b, err
	}
	if count == 0 || count >= uint32(len(physical)) {
		return b, ErrInvalid
	}
	b.physicalDirectory = windows.UTF16ToString(physical[:count])
	stat, err := b.stat(ctx, parent.current)
	if err != nil {
		return b, err
	}
	b.evidence.Directory = stat.identity
	if expected != nil {
		if b.evidence.Directory != expected.Directory {
			return b, ErrExportTargetConflict
		}
		b.evidence = *expected
	}
	mode := ReadOnly
	var sd *windows.SECURITY_DESCRIPTOR
	if expected == nil {
		mode = CreateNew
		sd, err = privateSD(parent.user.User.Sid, true)
		if err != nil {
			return b, err
		}
	}
	transaction, err := openNative(ctx, gate, parent.current.handle, transactionName, true, mode, sd)
	if transaction != nil {
		b.transaction = &StateDir{gate: gate, current: transaction, owned: []*nativeFile{transaction}, user: parent.user}
	}
	if err != nil {
		if publication && exportTargetNotFound(err) {
			b.ready = true
			return b, nil
		}
		return b, err
	}
	stat, err = b.stat(ctx, transaction)
	if err != nil {
		return b, err
	}
	if !stat.directory || !stat.private {
		return b, ErrPermissions
	}
	if expected != nil && stat.identity != expected.TransactionDirectory {
		return b, ErrExportTargetConflict
	}
	b.evidence.TransactionDirectory = stat.identity
	b.transaction.ready = true
	if err = b.initLease(ctx, exportID, expected == nil); err != nil {
		return b, err
	}
	mode = ReadWrite
	sd = nil
	if expected == nil {
		mode = CreateNew
		sd, err = privateSD(parent.user.User.Sid, false)
		if err != nil {
			return b, err
		}
	}
	file, err := openNative(ctx, gate, transaction.handle, "output.tmp", false, mode, sd)
	if file != nil {
		b.owned = append(b.owned, file)
		b.file = &StateFile{gate: gate, file: file, writable: true}
	}
	if err != nil {
		if publication && exportTargetNotFound(err) {
			b.ready = true
			return b, nil
		}
		return b, err
	}
	stat, err = b.stat(ctx, file)
	if err != nil {
		return b, err
	}
	if !stat.regular || !stat.private || stat.bytes < 0 || stat.links != 1 && !(publication && stat.links == 2) {
		return b, ErrPermissions
	}
	if expected != nil && stat.identity != expected.Temp {
		return b, ErrExportTargetConflict
	}
	b.evidence.Temp = stat.identity
	b.file.ready = true
	b.ready = true
	return b, nil
}

// stat переводит NT handle metadata и owner-only DACL в общие свойства.
func (b *nativeExportTarget) stat(ctx context.Context, file *nativeFile) (exportTargetInfo, error) {
	var info windows.ByHandleFileInformation
	if err := b.call(ctx, StatCall, file, func() error { return windows.GetFileInformationByHandle(file.handle, &info) }); err != nil {
		return exportTargetInfo{}, err
	}
	size := windowsSaveSize(info)
	if size > math.MaxInt64 {
		return exportTargetInfo{}, ErrInvalid
	}
	private := false
	err := verifyPrivate(ctx, b.gate, file, b.parent.user.User.Sid)
	if err == nil {
		private = true
	} else if !errors.Is(err, ErrPermissions) {
		return exportTargetInfo{}, err
	}
	attributes := info.FileAttributes
	directory := attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
	regular := attributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) == 0
	return exportTargetInfo{identity: windowsSaveIdentity(info), bytes: int64(size), links: uint64(info.NumberOfLinks), directory: directory, regular: regular, private: private}, nil
}

// statName открывает только один известный leaf через NT relative handle.
func (b *nativeExportTarget) statName(ctx context.Context, parent *StateDir, name string) (node exportTargetInfo, failure error) {
	if parent == nil || !parent.ready {
		return node, ErrClosed
	}
	directory := parent == b.parent && name == b.transactionName
	file, err := openNative(ctx, b.gate, parent.current.handle, name, directory, ReadOnly, nil)
	if file != nil {
		b.owned = append(b.owned, file)
		defer func() { failure = errors.Join(failure, safeError(file.close(ctx, b.gate))) }()
	}
	if err != nil {
		return node, err
	}
	return b.stat(ctx, file)
}

// openRead удерживает inspection handle до подтверждения Close/выхода owner.
func (b *nativeExportTarget) openRead(ctx context.Context, parent *StateDir, name string) (*StateFile, error) {
	if parent == nil || !parent.ready {
		return nil, ErrClosed
	}
	file, err := openNative(ctx, b.gate, parent.current.handle, name, false, ReadOnly, nil)
	if file == nil {
		return nil, err
	}
	b.owned = append(b.owned, file)
	return &StateFile{gate: b.gate, file: file, ready: err == nil}, err
}

// openSync открывает leaf с правом записи только для FlushFileBuffers: на handle
// только для чтения Windows отказывает в сбросе буферов с ERROR_ACCESS_DENIED.
func (b *nativeExportTarget) openSync(ctx context.Context, parent *StateDir, name string) (*StateFile, error) {
	if parent == nil || !parent.ready {
		return nil, ErrClosed
	}
	file, err := openNative(ctx, b.gate, parent.current.handle, name, false, ReadWrite, nil)
	if file == nil {
		return nil, err
	}
	b.owned = append(b.owned, file)
	return &StateFile{gate: b.gate, file: file, ready: err == nil}, err
}

// exportTargetNotFound различает доказанное отсутствие имени и sharing/ACL отказ.
func exportTargetNotFound(err error) bool {
	return ntNotFound(err) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

// exportTargetExists распознаёт только no-clobber конфликт имени.
func exportTargetExists(err error) bool {
	return errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS)
}

// linkTemp публикует hardlink без замены. Путь GUID стабилен; parent/transaction
// удержаны без SHARE_DELETE, а открытый parent запрещает NTFS rename его предков;
// private DACL защищает temp namespace.
func (b *nativeExportTarget) linkTemp(ctx context.Context) (attempted, published bool, err error) {
	destination, err := windows.UTF16PtrFromString(filepath.Join(b.physicalDirectory, filepath.Base(b.destination)))
	if err != nil {
		return false, false, ErrInvalid
	}
	temp, err := windows.UTF16PtrFromString(filepath.Join(b.physicalDirectory, b.transactionName, "output.tmp"))
	if err != nil {
		return false, false, ErrInvalid
	}
	err = b.gate.Do(ctx, IOCall{Kind: LinkCall, Handle: b.parent.current.token, Publishing: true}, func() error {
		attempted = true
		b.attempted = true
		result := windows.CreateHardLink(destination, temp, 0)
		published = result == nil
		return result
	})
	return
}

// removeTemp удаляет только checked leaf внутри private transaction. На Windows
// disposition относится к открытому handle, а не повторно разрешённому user path.
func (b *nativeExportTarget) removeTemp(ctx context.Context) (failure error) {
	file, err := openNative(ctx, b.gate, b.transaction.current.handle, "output.tmp", false, cacheDeleteMode, nil)
	if file != nil {
		b.owned = append(b.owned, file)
		defer func() { failure = errors.Join(failure, safeError(file.close(ctx, b.gate))) }()
	}
	if err != nil {
		return err
	}
	stat, err := b.stat(ctx, file)
	if err != nil {
		return err
	}
	if !stat.private || stat.identity != b.evidence.Temp {
		return ErrExportTargetConflict
	}
	return b.call(ctx, UnlinkCall, file, func() error {
		disposition := byte(1)
		return windows.SetFileInformationByHandle(file.handle, windows.FileDispositionInfo, &disposition, 1)
	})
}

// removeTransaction удаляет только пустой private каталог с прежней identity.
func (b *nativeExportTarget) removeTransaction(ctx context.Context) (failure error) {
	file, err := openNative(ctx, b.gate, b.parent.current.handle, b.transactionName, true, cacheDeleteMode, nil)
	if file != nil {
		b.owned = append(b.owned, file)
		defer func() { failure = errors.Join(failure, safeError(file.close(ctx, b.gate))) }()
	}
	if err != nil {
		return err
	}
	stat, err := b.stat(ctx, file)
	if err != nil {
		return err
	}
	if !stat.directory || !stat.private || stat.identity != b.evidence.TransactionDirectory {
		return ErrExportTargetConflict
	}
	return b.call(ctx, UnlinkCall, file, func() error {
		disposition := byte(1)
		return windows.SetFileInformationByHandle(file.handle, windows.FileDispositionInfo, &disposition, 1)
	})
}

// removeLease проверяет private lock leaf и удаляет его через handle disposition.
func (b *nativeExportTarget) removeLease(ctx context.Context) (failure error) {
	file, err := openNative(ctx, b.gate, b.transaction.current.handle, objectFilename(b.leaseName), false, cacheDeleteMode, nil)
	if file != nil {
		b.owned = append(b.owned, file)
		defer func() { failure = errors.Join(failure, safeError(file.close(ctx, b.gate))) }()
	}
	if err != nil {
		return err
	}
	stat, err := b.stat(ctx, file)
	if err != nil {
		return err
	}
	if !stat.private || !stat.regular || stat.links != 1 || stat.identity != b.leaseIdentity {
		return ErrExportTargetConflict
	}
	return b.call(ctx, UnlinkCall, file, func() error {
		disposition := byte(1)
		return windows.SetFileInformationByHandle(file.handle, windows.FileDispositionInfo, &disposition, 1)
	})
}
