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
// Handle каталога назначения без SHARE_DELETE удерживает путь для ReplaceFileW:
// NTFS не переименовывает предков каталога, в котором открыт handle.
type WindowsSaveBackend struct {
	gate                    IOGate
	parent                  *StateDir
	recorder                SaveRecorder
	evidence                SaveEvidence
	owned                   []*nativeFile
	temp                    *windowsSaveTemp
	original, publishedFile *nativeFile
	originalInfo            windows.ByHandleFileInformation
	// originalOwner — копия SID из того же снимка, что MetadataSHA256.
	// Удерживается до публикации; чужой/групповой SID сам по себе не запрещает Save.
	originalOwner                                                *windows.SID
	physical                                                     string
	replace                                                      *windows.LazyProc
	ready, closed, checked, armed, attempted, published, durable bool
	checkAttempted, armAttempted                                 bool
	// verifiedVersion — наблюдаемая версия опубликованного handle после Verify.
	verifiedVersion source.SourceVersion
}

// windowsSaveTemp владеет последовательным draft: data, текущие digest/bytes, identity и флаги Sync/Close/отказа.
type windowsSaveTemp struct {
	mu                     sync.Mutex
	data                   *StateFile
	digest                 hash.Hash
	bytes                  uint64
	identity               source.FileIdentity
	closed, synced, failed bool
}

// windowsSavedAttributes перечисляет сохраняемые hidden/system/not-indexed атрибуты.
const windowsSavedAttributes = windows.FILE_ATTRIBUTE_HIDDEN | windows.FILE_ATTRIBUTE_SYSTEM | windows.FILE_ATTRIBUTE_NOT_CONTENT_INDEXED

// windowsKnownSaveAttributes допускает только известные переносимые атрибуты обычного файла.
const windowsKnownSaveAttributes = windowsSavedAttributes | windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_NORMAL

// windowsSaveIdentity связывает volume serial и file index без сужения 64-bit идентичности.
func windowsSaveIdentity(info windows.ByHandleFileInformation) source.FileIdentity {
	return source.FileIdentity{System: "Windows", VolumeID: uint64(info.VolumeSerialNumber), FileLow: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}
}

// windowsSaveSize объединяет high/low DWORD размера файла.
func windowsSaveSize(info windows.ByHandleFileInformation) uint64 {
	return uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
}

// windowsSaveVersion переводит FILETIME в Unix seconds/nanos для той же identity/generation без полного hash.
func windowsSaveVersion(info windows.ByHandleFileInformation, generation uint64) source.SourceVersion {
	ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	return source.SourceVersion{Generation: generation, Identity: windowsSaveIdentity(info), Size: windowsSaveSize(info), Modified: source.Timestamp{Seconds: int64(ticks/10000000) - 11644473600, Nanoseconds: uint32(ticks%10000000) * 100}}
}

// OpenWindowsSave открывает назначение absolute под ctx через gate для
// operationID и recorder. Требует локальный NTFS с persistent ACL, удерживает
// каталог назначения и private transaction directory. Возвращает backend либо ошибку
// пути/профиля/прав/I/O; ненулевой partial owner требует Close/Wait.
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
	parent, err := openStateRoot(ctx, gate, filepath.Dir(path), false, false)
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

// call проводит один syscall через gate, сохраняя безопасную ошибку и владение handle.
func (b *WindowsSaveBackend) call(ctx context.Context, kind CallKind, file *nativeFile, action func() error) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed || b.parent == nil || !b.parent.ready || file == nil {
		return ErrClosed
	}
	return safeError(b.gate.Do(ctx, IOCall{Kind: kind, Handle: file.token}, action))
}

// open резервирует/открывает дочерний файл и сохраняет каждый ненулевой owner даже при ошибке.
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

// info проверяет обычный disk handle, исключая reparse/device/directory.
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

// abs строит wide GUID-путь имени относительно удержанного физического тома.
func (b *WindowsSaveBackend) abs(name string) (*uint16, error) {
	return windows.UTF16PtrFromString(b.physical + `\` + name)
}

// absent доказывает отсутствие имени, не принимая AccessDenied за NotFound.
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

// metadata возвращает hash сохраняемых metadata и независимую копию owner SID.
// В hash входят owner, атрибуты и время создания. DACL/группа в hash не входят: после ReplaceFileW
// и restoreDACL группа файла и флаг автонаследования DACL могут отличаться от
// исходных при тех же записях доступа, и по решению владельца продукта такое
// расхождение не считается ошибкой публикации. Именованные потоки данных (ADS) не проверяются и
// в hash не входят: агент безопасности асинхронно добавляет ADS в файлы тома,
// поэтому по решению владельца продукта потоки игнорируются. ReplaceFileW
// переносит в опубликованный файл именованные потоки замещаемого файла, которых
// нет у замещающего; одноимённый поток замещающего файла остаётся без изменений.
func (b *WindowsSaveBackend) metadata(ctx context.Context, file *nativeFile, info windows.ByHandleFileInformation) ([32]byte, *windows.SID, error) {
	var sd *windows.SECURITY_DESCRIPTOR
	err := b.call(ctx, PermissionsCall, file, func() error {
		var err error
		sd, err = windows.GetSecurityInfo(file.handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
		return err
	})
	if err != nil {
		return [32]byte{}, nil, err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.IsValid() {
		return [32]byte{}, nil, ErrPermissions
	}
	owner, err = owner.Copy()
	if err != nil {
		return [32]byte{}, nil, safeError(err)
	}
	ownerName := owner.String()
	if ownerName == "" {
		return [32]byte{}, nil, ErrPermissions
	}
	digest := sha256.New()
	var fixed [12]byte
	binary.LittleEndian.PutUint32(fixed[:4], info.FileAttributes&windowsSavedAttributes)
	binary.LittleEndian.PutUint32(fixed[4:8], info.CreationTime.LowDateTime)
	binary.LittleEndian.PutUint32(fixed[8:12], info.CreationTime.HighDateTime)
	_, _ = digest.Write(fixed[:])
	_, _ = digest.Write([]byte(ownerName))
	var result [32]byte
	copy(result[:], digest.Sum(nil))
	return result, owner, nil
}

// hash читает полный файл ограниченными порциями и повторно сверяет наблюдаемую версию handle.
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

// CreateTemp создаёт исключительным образом private draft b под ctx.
// Возвращает SaveTemp для последовательной записи либо ошибку состояния/
// прав/I/O; внутренние partial handles остаются у b до Close/Wait.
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
	meta, _, err := b.metadata(ctx, file, info)
	if err != nil {
		return nil, err
	}
	b.evidence.MetadataSHA256 = meta
	b.temp = &windowsSaveTemp{data: &StateFile{gate: b.gate, file: file, ready: true, writable: true}, digest: sha256.New(), identity: windowsSaveIdentity(info)}
	return b.temp, nil
}

// WriteAt добавляет data к f под ctx только по offset текущей длины.
// Возвращает число байтов и ошибку; короткая запись отравляет draft,
// после Sync/Close запись запрещена, hash обновляется только при полном успехе.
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

// Sync подтверждает данные f под ctx и запрещает последующую запись.
// Возвращает ошибку аргументов/состояния/I/O; отказ отравляет draft.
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

// Close выполняет однократное закрытие f под ctx, возвращая ошибку
// аргументов/состояния/ОС. Неуспешный исход сохраняет физическое владение
// до Wait; не означает готовность draft к публикации.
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

// updateTemp переносит identity/длину/hash draft только после успешных Sync и Close.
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

// RecordStage проверяет фактический stage b и записывает evidence под
// ctx через recorder. Возвращает ошибку состояния/журнала; успех меняет
// локальный этап, но ранние стадии не подтверждают завершённый Save.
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

// CheckDestination сверяет назначение b с options под ctx, включая
// identity, metadata и полный hash существующего файла либо отсутствие
// нового. Возвращает ошибку конфликта/профиля/прав/I/O, не публикуя temp.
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
		meta, owner, err := b.metadata(ctx, original, info)
		if err != nil {
			return err
		}
		b.originalInfo = info
		b.originalOwner = owner
		b.evidence.MetadataSHA256 = meta
	} else if err = b.absent(ctx, filepath.Base(b.evidence.Destination)); err != nil {
		return err
	}
	b.checked = true
	return nil
}

// checkOriginal повторно доказывает identity, metadata, обычный поток и полный hash удержанного назначения.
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
	meta, _, err := b.metadata(ctx, b.original, info)
	if err != nil {
		return err
	}
	if meta != b.evidence.MetadataSHA256 {
		return ErrSaveConflict
	}
	// Каталог назначения и открытый original без SHARE_DELETE не допускают подмену имени.
	return nil
}

// backup создаёт автономную private копию прежнего содержимого и подтверждает её hash/Flush.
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
	// Проверка назначения owner выполняется до копирования байтов: при отказе
	// даже частично изменённый owner пустого probe не раскрывает private данные.
	if err = b.preflightOwner(ctx, backup); err != nil {
		return err
	}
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

// setOwner назначает owner имени через один разрешённый Windows security call.
// Права проверяет ОС; привилегии процесса не включаются и DACL не расширяется.
func (b *WindowsSaveBackend) setOwner(ctx context.Context, file *nativeFile, name string, owner *windows.SID) error {
	return b.call(ctx, PermissionsCall, file, func() error {
		return windows.SetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
	})
}

// preflightOwner проверяет перенос owner на пустом backup и возвращает ему
// private owner до первой записи. Ошибка запрещает публикацию исходного файла.
func (b *WindowsSaveBackend) preflightOwner(ctx context.Context, file *nativeFile) error {
	user := b.parent.user.User.Sid
	if b.originalOwner == nil {
		return ErrInvalid
	}
	if b.originalOwner.Equals(user) {
		return nil
	}
	path, err := b.abs(b.evidence.Backup)
	if err != nil {
		return err
	}
	name := windows.UTF16PtrToString(path)
	assignError := b.setOwner(ctx, file, name, b.originalOwner)
	// Gate может сообщить ошибку после выполненного syscall. Поэтому попытка
	// возврата private owner обязательна и при ошибке назначения; данных ещё нет.
	restoreError := b.setOwner(ctx, file, name, user)
	if restoreError != nil {
		return restoreError
	}
	if assignError != nil {
		if errors.Is(assignError, windows.ERROR_INVALID_OWNER) || errors.Is(assignError, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(assignError, windows.ERROR_ACCESS_DENIED) || errors.Is(assignError, ErrPermissions) {
			return ErrSaveAsRequired
		}
		return assignError
	}
	return safeError(verifyPrivate(ctx, b.gate, file, user))
}

// ArmPublication готовит сохранение b с options под ctx: проверяет
// кандидат/назначение, backup и metadata, подтверждает barrier и записывает
// armed evidence. Возвращает ошибку до публикации; повтор попытки запрещён.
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

// Publish выполняет единственную попытку изменения имён b по options
// под ctx. Возвращает SavePublication и ошибку отдельно: Unknown требует
// обследования, Published с ошибкой всё равно означает изменение имён.
// Устойчивость и точный hash подтверждаются последующими методами.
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
	var security *windows.SECURITY_DESCRIPTOR
	if options.Existing {
		if err := b.checkOriginal(ctx); err != nil {
			return SaveNotPublished, err
		}
		if err := b.absent(ctx, b.evidence.ReplacementBackup); err != nil {
			return SaveNotPublished, err
		}
		// Owner/DACL запоминаются до публикации. Owner сверяется со снимком,
		// а DACL затем восстанавливается относительно каталога назначения.
		if err := b.call(ctx, PermissionsCall, b.original, func() error {
			var err error
			security, err = windows.GetSecurityInfo(b.original.handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
			return err
		}); err != nil {
			return SaveNotPublished, err
		}
		owner, _, err := security.Owner()
		if err != nil || owner == nil || !owner.Equals(b.originalOwner) {
			return SaveNotPublished, ErrSaveConflict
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
	if b.published && err == nil {
		err = b.restoreDACL(ctx, destination, security)
	}
	return publication, safeError(err)
}

// restoreDACL восстанавливает owner и DACL прежнего файла после публикации.
// Owner назначается раньше DACL: private DACL candidate ещё предоставляет
// процессу WRITE_OWNER, а исходный DACL может не предоставлять этого права.
// ReplaceFileW переносит DACL замещаемого файла на candidate, пока тот лежит
// в private каталоге транзакции, поэтому унаследованные ACE вычисляются от
// этого каталога: файл с наследуемым DACL получает единственную ACE владельца.
// SetNamedSecurityInfo пересчитывает наследование от каталога назначения;
// защищённый DACL прежнего файла остаётся защищённым.
func (b *WindowsSaveBackend) restoreDACL(ctx context.Context, destination *uint16, security *windows.SECURITY_DESCRIPTOR) error {
	dacl, _, err := security.DACL()
	if err != nil {
		return err
	}
	control, _, err := security.Control()
	if err != nil {
		return err
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if control&windows.SE_DACL_PROTECTED != 0 {
		info = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	name := windows.UTF16PtrToString(destination)
	if b.originalOwner != nil && !b.originalOwner.Equals(b.parent.user.User.Sid) {
		if err := b.setOwner(ctx, b.parent.current, name, b.originalOwner); err != nil {
			return err
		}
	}
	return b.gate.Do(ctx, IOCall{Kind: PermissionsCall, Handle: b.parent.current.token}, func() error {
		return windows.SetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil)
	})
}

// VerifyPublished перечитывает опубликованный файл b под ctx и сверяет
// identity/размер/metadata/полный hash с temp. Возвращает ошибку состояния,
// конфликта/профиля/I/O; до успеха PublishedVersion не подтверждена.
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
	metadata, _, err := b.metadata(ctx, file, info)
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

// SyncPublication подтверждает barrier опубликованных имён b под ctx.
// Возвращает ошибку состояния/I/O; только успех разрешает этап SaveDurable,
// сам durable journal этап записывается отдельно через RecordStage.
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

// Close закрывает все принадлежащие b handles под ctx и возвращает
// объединённые ошибки. Temp/backup/журнал не удаляются; ошибка не заменяет
// физический Wait и не разрешает повторить неоднозначную публикацию.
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
