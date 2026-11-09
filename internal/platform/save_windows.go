//go:build windows

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
)

// WindowsSaveBackend принадлежит одному State owner. Все операции ОС получают
// IOGate permit. Close не удаляет ни одного участника и не заменяет Wait процесса.
// Ancestor directory handles без SHARE_DELETE удерживают путь для ReplaceFileW.
type WindowsSaveBackend struct {
	gate                                                         IOGate
	parent                                                       *StateDir
	recorder                                                     SaveRecorder
	evidence                                                     SaveEvidence
	owned                                                        []*nativeFile
	temp                                                         *windowsSaveTemp
	original, publishedFile                                      *nativeFile
	originalInfo                                                 windows.ByHandleFileInformation
	physical                                                     string
	replace                                                      *windows.LazyProc
	ready, closed, checked, armed, attempted, published, durable bool
	checkAttempted, armAttempted                                 bool
	// verifiedVersion — наблюдаемая версия опубликованного handle после Verify.
	verifiedVersion source.SourceVersion
}
type windowsSaveTemp struct {
	mu                     sync.Mutex
	data                   *StateFile
	digest                 hash.Hash
	bytes                  uint64
	identity               source.FileIdentity
	closed, synced, failed bool
}

const windowsSavedAttributes = windows.FILE_ATTRIBUTE_HIDDEN | windows.FILE_ATTRIBUTE_SYSTEM | windows.FILE_ATTRIBUTE_NOT_CONTENT_INDEXED
const windowsKnownSaveAttributes = windowsSavedAttributes | windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_NORMAL

func windowsSaveIdentity(info windows.ByHandleFileInformation) source.FileIdentity {
	return source.FileIdentity{System: "Windows", VolumeID: uint64(info.VolumeSerialNumber), FileLow: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}
}
func windowsSaveSize(info windows.ByHandleFileInformation) uint64 {
	return uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
}
func windowsSaveVersion(info windows.ByHandleFileInformation, generation uint64) source.SourceVersion {
	ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	return source.SourceVersion{Generation: generation, Identity: windowsSaveIdentity(info), Size: windowsSaveSize(info), Modified: source.Timestamp{Seconds: int64(ticks/10000000) - 11644473600, Nanoseconds: uint32(ticks%10000000) * 100}}
}
func OpenWindowsSave(ctx context.Context, gate IOGate, absolute string, operationID uint64, recorder SaveRecorder) (*WindowsSaveBackend, error) {
	if ctx == nil || gate == nil || recorder == nil || operationID == 0 {
		return nil, ErrInvalid
	}
	path, err := source.NormalizePath("", absolute)
	if err != nil {
		return nil, err
	}
	if strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		return nil, source.ErrInvalidPath
	}
	parent, err := openStateRootParents(ctx, gate, filepath.Dir(path), false, false, true)
	if parent == nil {
		return nil, err
	}
	transactionName := fmt.Sprintf(".uniedit-save-%016x", operationID)
	b := &WindowsSaveBackend{gate: gate, parent: parent, recorder: recorder, evidence: SaveEvidence{OperationID: operationID, Destination: path, Temp: transactionName + `\candidate.tmp`, Backup: transactionName + `\snapshot.bak`, ReplacementBackup: transactionName + `\replaced.bak`}}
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
	// GUID path не зависит от последующей смены drive-letter mapping. Верхний
	// предел — диапазон Win32 wide path, не ограничение размера документа.
	pathBuffer := make([]uint16, 32768)
	var n uint32
	err = b.call(ctx, StatCall, parent.current, func() error {
		var err error
		n, err = windows.GetFinalPathNameByHandle(parent.current.handle, &pathBuffer[0], uint32(len(pathBuffer)), 1)
		return err
	})
	if err != nil {
		return b, err
	}
	if n == 0 || n >= uint32(len(pathBuffer)) {
		return b, source.ErrNaturalLimit
	}
	b.physical = strings.TrimRight(windows.UTF16ToString(pathBuffer[:n]), `\`)
	if !strings.HasPrefix(strings.ToLower(b.physical), `\\?\volume{`) {
		return b, ErrSaveAsRequired
	}
	b.evidence.PhysicalDirectory = b.physical
	b.replace = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReplaceFileW")
	if err = b.call(ctx, SystemInfoCall, parent.current, b.replace.Find); err != nil {
		return b, err
	}
	// Отдельный private каталог того же тома защищает все participant names
	// от DELETE_CHILD чужого writer в общем родительском каталоге. Его handle
	// без SHARE_DELETE удерживается до Close/Wait; CreateNew не берёт чужой каталог.
	sd, err := privateSD(parent.user.User.Sid, true)
	if err != nil {
		return b, err
	}
	transaction, err := openNative(ctx, gate, parent.current.handle, transactionName, true, CreateNew, sd)
	if transaction != nil {
		b.owned = append(b.owned, transaction)
	}
	if err != nil {
		return b, safeError(err)
	}
	if err = verifyPrivate(ctx, gate, transaction, parent.user.User.Sid); err != nil {
		return b, safeError(err)
	}
	var transactionInfo windows.ByHandleFileInformation
	if err = b.call(ctx, StatCall, transaction, func() error { return windows.GetFileInformationByHandle(transaction.handle, &transactionInfo) }); err != nil {
		return b, err
	}
	if transactionInfo.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || transactionInfo.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return b, ErrPermissions
	}
	b.evidence.TransactionDirectoryIdentity = windowsSaveIdentity(transactionInfo)
	b.ready = true
	return b, nil
}
func (b *WindowsSaveBackend) call(ctx context.Context, kind CallKind, file *nativeFile, action func() error) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed || b.parent == nil || !b.parent.ready || file == nil {
		return ErrClosed
	}
	return safeError(b.gate.Do(ctx, IOCall{Kind: kind, Handle: file.token}, action))
}
func (b *WindowsSaveBackend) open(ctx context.Context, name string, mode OpenMode, private bool) (*nativeFile, error) {
	var sd *windows.SECURITY_DESCRIPTOR
	var err error
	if private {
		sd, err = privateSD(b.parent.user.User.Sid, false)
		if err != nil {
			return nil, err
		}
	}
	file, err := openNative(ctx, b.gate, b.parent.current.handle, name, false, mode, sd)
	if file != nil {
		b.owned = append(b.owned, file)
	}
	return file, safeError(err)
}
func (b *WindowsSaveBackend) info(ctx context.Context, file *nativeFile) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	err := b.call(ctx, StatCall, file, func() error { return windows.GetFileInformationByHandle(file.handle, &info) })
	if err != nil {
		return info, err
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&^uint32(windowsKnownSaveAttributes) != 0 {
		return info, ErrSaveAsRequired
	}
	return info, nil
}
func (b *WindowsSaveBackend) abs(name string) (*uint16, error) {
	return windows.UTF16PtrFromString(b.physical + `\` + name)
}
func (b *WindowsSaveBackend) absent(ctx context.Context, name string) error {
	file, err := b.open(ctx, name, ReadOnly, false)
	if file != nil {
		return ErrSaveConflict
	}
	if ntNotFound(err) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrInvalid
}
func (b *WindowsSaveBackend) metadata(ctx context.Context, file *nativeFile, info windows.ByHandleFileInformation) ([32]byte, error) {
	var sd *windows.SECURITY_DESCRIPTOR
	err := b.call(ctx, PermissionsCall, file, func() error {
		var err error
		sd, err = windows.GetSecurityInfo(file.handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		return err
	})
	if err != nil {
		return [32]byte{}, err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(b.parent.user.User.Sid) {
		return [32]byte{}, ErrSaveAsRequired
	}
	// В этом профиле нет ADS/EFS/compression/reparse: они не теряются молча, а
	// требуют нового обычного файла. Проверка stream list bounded, не текста.
	var streams [128]byte
	err = b.call(ctx, StatCall, file, func() error {
		return windows.GetFileInformationByHandleEx(file.handle, 7, &streams[0], uint32(len(streams)))
	})
	if err != nil {
		return [32]byte{}, errors.Join(ErrSaveAsRequired, err)
	}
	if err = windowsSingleDataStream(streams[:], windowsSaveSize(info)); err != nil {
		return [32]byte{}, err
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte(sd.String()))
	var fixed [12]byte
	binary.LittleEndian.PutUint32(fixed[:4], info.FileAttributes&windowsSavedAttributes)
	binary.LittleEndian.PutUint32(fixed[4:8], info.CreationTime.LowDateTime)
	binary.LittleEndian.PutUint32(fixed[8:12], info.CreationTime.HighDateTime)
	_, _ = digest.Write(fixed[:])
	var result [32]byte
	copy(result[:], digest.Sum(nil))
	return result, nil
}
func (b *WindowsSaveBackend) hash(ctx context.Context, file *nativeFile, expected windows.ByHandleFileInformation) ([32]byte, error) {
	digest := sha256.New()
	data := &StateFile{gate: b.gate, file: file, ready: true}
	size := windowsSaveSize(expected)
	var buffer [64 << 10]byte
	for offset := uint64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return [32]byte{}, err
		}
		count := min(uint64(len(buffer)), size-offset)
		n, err := data.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return [32]byte{}, err
		}
		if uint64(n) != count {
			return [32]byte{}, io.ErrUnexpectedEOF
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
	}
	after, err := b.info(ctx, file)
	if err != nil {
		return [32]byte{}, err
	}
	if windowsSaveIdentity(after) != windowsSaveIdentity(expected) || !windowsSaveVersion(after, 1).ObservedEqual(windowsSaveVersion(expected, 1)) {
		return [32]byte{}, ErrSaveConflict
	}
	var result [32]byte
	copy(result[:], digest.Sum(nil))
	return result, nil
}
func (b *WindowsSaveBackend) CreateTemp(ctx context.Context) (SaveTemp, error) {
	if ctx == nil || !b.ready || b.closed || b.temp != nil {
		return nil, ErrInvalid
	}
	file, err := b.open(ctx, b.evidence.Temp, CreateNew, true)
	if err != nil {
		return nil, err
	}
	info, err := b.info(ctx, file)
	if err != nil {
		return nil, err
	}
	if err = verifyPrivate(ctx, b.gate, file, b.parent.user.User.Sid); err != nil {
		return nil, safeError(err)
	}
	meta, err := b.metadata(ctx, file, info)
	if err != nil {
		return nil, err
	}
	b.evidence.MetadataSHA256 = meta
	b.temp = &windowsSaveTemp{data: &StateFile{gate: b.gate, file: file, ready: true, writable: true}, digest: sha256.New(), identity: windowsSaveIdentity(info)}
	return b.temp, nil
}
func (f *windowsSaveTemp) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if ctx == nil {
		return 0, ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.synced || f.failed || offset < 0 || uint64(offset) != f.bytes {
		return 0, ErrInvalid
	}
	n, err := f.data.WriteAt(ctx, data, offset)
	if err != nil || n != len(data) {
		f.failed = true
		if err == nil {
			err = io.ErrShortWrite
		}
		return n, err
	}
	_, _ = f.digest.Write(data)
	f.bytes += uint64(n)
	return n, nil
}
func (f *windowsSaveTemp) Sync(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.failed {
		return ErrInvalid
	}
	if err := f.data.Sync(ctx); err != nil {
		f.failed = true
		return err
	}
	f.synced = true
	return nil
}
func (f *windowsSaveTemp) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return ErrClosed
	}
	err := f.data.Close(ctx)
	f.closed = true
	if err != nil {
		f.failed = true
	}
	return err
}
func (b *WindowsSaveBackend) updateTemp() error {
	if b.temp == nil {
		return ErrInvalid
	}
	b.temp.mu.Lock()
	defer b.temp.mu.Unlock()
	if !b.temp.synced || !b.temp.closed || b.temp.failed {
		return ErrInvalid
	}
	b.evidence.TempIdentity = b.temp.identity
	b.evidence.TempBytes = b.temp.bytes
	copy(b.evidence.TempSHA256[:], b.temp.digest.Sum(nil))
	return nil
}
func (b *WindowsSaveBackend) RecordStage(ctx context.Context, stage SaveStage) error {
	if ctx == nil || b.closed {
		return ErrInvalid
	}
	if err := b.updateTemp(); err != nil {
		return err
	}
	switch stage {
	case SavePrepared:
		if b.evidence.Stage != "" {
			return ErrInvalid
		}
	case SaveVersionChecked:
		if b.evidence.Stage != SavePrepared || !b.checked {
			return ErrInvalid
		}
	case SavePublishedStage:
		if !b.published || b.evidence.Stage != SaveVersionChecked {
			return ErrInvalid
		}
	case SaveDurable:
		if !b.durable || b.evidence.Stage != SavePublishedStage || b.verifiedVersion.Validate() != nil {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	next := b.evidence
	next.Stage = stage
	if err := b.recorder.RecordSave(ctx, next); err != nil {
		return err
	}
	b.evidence = next
	return nil
}
func (b *WindowsSaveBackend) CheckDestination(ctx context.Context, options SaveOptions) error {
	if ctx == nil || b.closed || !b.ready || b.checkAttempted || b.evidence.Stage != SavePrepared {
		return ErrInvalid
	}
	b.checkAttempted = true
	if options.Existing {
		if options.Expected.Validate() != nil || !options.Expected.HasFullHash || options.Expected.Identity.System != "Windows" {
			return ErrInvalid
		}
	} else if options.Expected != (source.SourceVersion{}) {
		return ErrInvalid
	}
	lock, err := b.open(ctx, ".uniedit-save.lock", CreateNew, true)
	if err != nil && lock == nil && (errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION)) {
		lock, err = b.open(ctx, ".uniedit-save.lock", ReadWrite, false)
	}
	if err != nil {
		return err
	}
	if err = verifyPrivate(ctx, b.gate, lock, b.parent.user.User.Sid); err != nil {
		return safeError(err)
	}
	var overlapped windows.Overlapped
	if err = b.call(ctx, PermissionsCall, lock, func() error {
		return windows.LockFileEx(lock.handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	}); err != nil {
		return err
	}
	b.evidence.Options = options
	if options.Existing {
		original, err := b.open(ctx, filepath.Base(b.evidence.Destination), ReadWrite, false)
		if err != nil {
			return err
		}
		b.original = original
		info, err := b.info(ctx, original)
		if err != nil {
			return err
		}
		if !options.Expected.ObservedEqual(windowsSaveVersion(info, options.Expected.Generation)) {
			return ErrSaveConflict
		}
		hash, err := b.hash(ctx, original, info)
		if err != nil {
			return err
		}
		if hash != options.Expected.FullHash {
			return ErrSaveConflict
		}
		meta, err := b.metadata(ctx, original, info)
		if err != nil {
			return err
		}
		b.originalInfo = info
		b.evidence.MetadataSHA256 = meta
	} else if err = b.absent(ctx, filepath.Base(b.evidence.Destination)); err != nil {
		return err
	}
	b.checked = true
	return nil
}
func (b *WindowsSaveBackend) checkOriginal(ctx context.Context) error {
	info, err := b.info(ctx, b.original)
	if err != nil {
		return err
	}
	expected := b.evidence.Options.Expected
	if !expected.ObservedEqual(windowsSaveVersion(info, expected.Generation)) {
		return ErrSaveConflict
	}
	hash, err := b.hash(ctx, b.original, info)
	if err != nil {
		return err
	}
	if hash != expected.FullHash {
		return ErrSaveConflict
	}
	meta, err := b.metadata(ctx, b.original, info)
	if err != nil {
		return err
	}
	if meta != b.evidence.MetadataSHA256 {
		return ErrSaveConflict
	}
	// Ancestors и открытый original без SHARE_DELETE не допускают подмену имени.
	return nil
}
func (b *WindowsSaveBackend) backup(ctx context.Context) error {
	backup, err := b.open(ctx, b.evidence.Backup, CreateNew, true)
	if err != nil {
		return err
	}
	info, err := b.info(ctx, backup)
	if err != nil {
		return err
	}
	b.evidence.BackupIdentity = windowsSaveIdentity(info)
	sourceFile := &StateFile{gate: b.gate, file: b.original, ready: true}
	target := &StateFile{gate: b.gate, file: backup, ready: true, writable: true}
	digest := sha256.New()
	var buffer [64 << 10]byte
	size := b.evidence.Options.Expected.Size
	for offset := uint64(0); offset < size; {
		count := min(uint64(len(buffer)), size-offset)
		n, err := sourceFile.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if uint64(n) != count {
			return io.ErrUnexpectedEOF
		}
		n, err = target.WriteAt(ctx, buffer[:count], int64(offset))
		if err != nil {
			return err
		}
		if uint64(n) != count {
			return io.ErrShortWrite
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
	}
	var hash [32]byte
	copy(hash[:], digest.Sum(nil))
	if hash != b.evidence.Options.Expected.FullHash {
		return ErrSaveConflict
	}
	if err = target.Sync(ctx); err != nil {
		return err
	}
	written, err := b.info(ctx, backup)
	if err != nil {
		return err
	}
	if windowsSaveSize(written) != size {
		return ErrSaveConflict
	}
	if hash, err = b.hash(ctx, backup, written); err != nil {
		return err
	} else if hash != b.evidence.Options.Expected.FullHash {
		return ErrSaveConflict
	}
	return target.Close(ctx)
}
func (b *WindowsSaveBackend) ArmPublication(ctx context.Context, options SaveOptions) error {
	if ctx == nil || b.closed || !b.checked || b.armAttempted || b.evidence.Stage != SaveVersionChecked || options != b.evidence.Options {
		return ErrInvalid
	}
	b.armAttempted = true
	temp, err := b.open(ctx, b.evidence.Temp, ReadWrite, false)
	if err != nil {
		return err
	}
	info, err := b.info(ctx, temp)
	if err != nil {
		return err
	}
	if windowsSaveIdentity(info) != b.evidence.TempIdentity || windowsSaveSize(info) != b.evidence.TempBytes {
		return ErrSaveConflict
	}
	hash, err := b.hash(ctx, temp, info)
	if err != nil {
		return err
	}
	if hash != b.evidence.TempSHA256 {
		return ErrSaveConflict
	}
	if err = verifyPrivate(ctx, b.gate, temp, b.parent.user.User.Sid); err != nil {
		return safeError(err)
	}
	if options.Existing {
		if err = b.checkOriginal(ctx); err != nil {
			return err
		}
		if err = b.backup(ctx); err != nil {
			return err
		}
		if err = b.absent(ctx, b.evidence.ReplacementBackup); err != nil {
			return err
		}
		attrs := b.originalInfo.FileAttributes&windowsSavedAttributes | windows.FILE_ATTRIBUTE_ARCHIVE
		name, err := b.abs(b.evidence.Temp)
		if err != nil {
			return err
		}
		if err = b.call(ctx, PermissionsCall, temp, func() error { return windows.SetFileAttributes(name, attrs) }); err != nil {
			return err
		}
		if err = b.call(ctx, SyncCall, temp, func() error { return windows.FlushFileBuffers(temp.handle) }); err != nil {
			return err
		}
		if err = b.checkOriginal(ctx); err != nil {
			return err
		}
	} else {
		if err = b.absent(ctx, filepath.Base(b.evidence.Destination)); err != nil {
			return err
		}
	}
	if err = temp.close(ctx, b.gate); err != nil {
		return safeError(err)
	}
	b.evidence.Armed = true
	if err = b.recorder.RecordSave(ctx, b.evidence); err != nil {
		return err
	}
	b.armed = true
	return nil
}

// Повторная проверка после durable Armed закрывает обычное окно подмены temp.
// Между Close и ReplaceFileW нет обещания CAS против чужого писателя; участники
// сохраняются, после операции обязательно проверяется именно TempIdentity/SHA.
func (b *WindowsSaveBackend) verifyTempAtPublication(ctx context.Context) error {
	file, err := b.open(ctx, b.evidence.Temp, ReadWrite, false)
	if err != nil {
		return err
	}
	info, err := b.info(ctx, file)
	if err != nil {
		return err
	}
	if windowsSaveIdentity(info) != b.evidence.TempIdentity || windowsSaveSize(info) != b.evidence.TempBytes {
		return ErrSaveConflict
	}
	hash, err := b.hash(ctx, file, info)
	if err != nil {
		return err
	}
	if hash != b.evidence.TempSHA256 {
		return ErrSaveConflict
	}
	if err = verifyPrivate(ctx, b.gate, file, b.parent.user.User.Sid); err != nil {
		return safeError(err)
	}
	return safeError(file.close(ctx, b.gate))
}
func (b *WindowsSaveBackend) Publish(ctx context.Context, options SaveOptions) (SavePublication, error) {
	if ctx == nil || b.closed || !b.armed || b.attempted || options != b.evidence.Options {
		return SaveNotPublished, ErrInvalid
	}
	b.attempted = true
	if err := ctx.Err(); err != nil {
		return SaveNotPublished, err
	}
	if err := b.verifyTempAtPublication(ctx); err != nil {
		return SaveNotPublished, err
	}
	if options.Existing {
		if err := b.checkOriginal(ctx); err != nil {
			return SaveNotPublished, err
		}
		if err := b.absent(ctx, b.evidence.ReplacementBackup); err != nil {
			return SaveNotPublished, err
		}
		if err := b.original.close(ctx, b.gate); err != nil {
			return SaveNotPublished, safeError(err)
		}
	}
	destination, err := b.abs(filepath.Base(b.evidence.Destination))
	if err != nil {
		return SaveNotPublished, err
	}
	temp, err := b.abs(b.evidence.Temp)
	if err != nil {
		return SaveNotPublished, err
	}
	if !options.Existing {
		attempted, succeeded, returned := false, false, false
		err = b.gate.Do(ctx, IOCall{Kind: RenameCall, Handle: b.parent.current.token, Publishing: true}, func() error {
			attempted = true
			err := windows.MoveFileEx(temp, destination, windows.MOVEFILE_WRITE_THROUGH)
			returned = true
			succeeded = err == nil
			return err
		})
		runtime.KeepAlive(temp)
		runtime.KeepAlive(destination)
		if succeeded {
			b.published = true
			return SavePublished, safeError(err)
		}
		if !attempted {
			return SaveNotPublished, safeError(err)
		}
		if returned && (errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS)) {
			return SaveNotPublished, ErrSaveConflict
		}
		return SavePublicationUnknown, safeError(err)
	}
	replacementBackup, err := b.abs(b.evidence.ReplacementBackup)
	if err != nil {
		return SaveNotPublished, err
	}
	outcome := WindowsReplaceResult{BackupSpecified: true}
	err = b.gate.Do(ctx, IOCall{Kind: ReplaceFileCall, Handle: b.parent.current.token, Publishing: true}, func() error {
		outcome.Attempted = true
		// Flags=0: WRITE_THROUGH не поддержан ReplaceFileW; ACL/merge errors никогда
		// не игнорируются. Все три имени на том же закреплённом локальном NTFS.
		result, _, callError := b.replace.Call(uintptr(unsafe.Pointer(destination)), uintptr(unsafe.Pointer(temp)), uintptr(unsafe.Pointer(replacementBackup)), 0, 0, 0)
		outcome.Returned = true
		outcome.Succeeded = result != 0
		if result != 0 {
			return nil
		}
		var code windows.Errno
		if errors.As(callError, &code) {
			outcome.Code = uint32(code)
		}
		if callError == nil || outcome.Code == 0 {
			return ErrInvalid
		}
		return callError
	})
	runtime.KeepAlive(destination)
	runtime.KeepAlive(temp)
	runtime.KeepAlive(replacementBackup)
	publication := outcome.Publication()
	b.published = publication == SavePublished
	return publication, safeError(err)
}
func (b *WindowsSaveBackend) VerifyPublished(ctx context.Context) error {
	if ctx == nil || b.closed || !b.published {
		return ErrInvalid
	}
	b.verifiedVersion = source.SourceVersion{}
	file, err := b.open(ctx, filepath.Base(b.evidence.Destination), ReadWrite, false)
	if err != nil {
		return err
	}
	b.publishedFile = file
	info, err := b.info(ctx, file)
	if err != nil {
		return err
	}
	if windowsSaveIdentity(info) != b.evidence.TempIdentity || windowsSaveSize(info) != b.evidence.TempBytes {
		return ErrSaveConflict
	}
	hash, err := b.hash(ctx, file, info)
	if err != nil {
		return err
	}
	if hash != b.evidence.TempSHA256 {
		return ErrSaveConflict
	}
	metadata, err := b.metadata(ctx, file, info)
	if err != nil {
		return err
	}
	if metadata != b.evidence.MetadataSHA256 {
		return ErrPermissions
	}
	generation := uint64(1)
	if b.evidence.Options.Existing {
		generation = b.evidence.Options.Expected.Generation
	}
	b.verifiedVersion = windowsSaveVersion(info, generation)
	b.verifiedVersion.HasFullHash = true
	b.verifiedVersion.FullHash = hash
	return nil
}

// PublishedVersion возвращает (version, true) после Verify/Flush/durable journal;
// при незавершённой операции результат нулевой и false. Метод не обращается к ОС
// и не гарантирует отсутствие последующей внешней записи в опубликованный файл.
func (b *WindowsSaveBackend) PublishedVersion() (source.SourceVersion, bool) {
	if b == nil || !b.durable || b.evidence.Stage != SaveDurable || b.verifiedVersion.Validate() != nil {
		return source.SourceVersion{}, false
	}
	return b.verifiedVersion, true
}
func (b *WindowsSaveBackend) SyncPublication(ctx context.Context) error {
	if ctx == nil || b.closed || !b.published || b.publishedFile == nil || b.durable || b.verifiedVersion.Validate() != nil {
		return ErrInvalid
	}
	// Windows подтверждает flush опубликованного handle с GENERIC_WRITE. Ошибка
	// оставляет PublishedDurabilityUncertain; ReplaceFileW повторно не вызывается.
	err := b.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: b.publishedFile.token, ConfirmsDurability: true}, func() error { return windows.FlushFileBuffers(b.publishedFile.handle) })
	if err != nil {
		return safeError(err)
	}
	b.durable = true
	return nil
}
func (b *WindowsSaveBackend) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b == nil {
		return nil
	}
	b.closed = true
	var failure error
	for i := len(b.owned) - 1; i >= 0; i-- {
		failure = errors.Join(failure, b.owned[i].close(ctx, b.gate))
	}
	if b.parent != nil {
		failure = errors.Join(failure, b.parent.Close(ctx))
	}
	return safeError(failure)
}
