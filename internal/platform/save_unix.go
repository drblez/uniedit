//go:build linux || darwin

package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"path/filepath"
	"runtime"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
)

// UnixSaveBackend принадлежит ровно одному state worker. Close закрывает только
// дескрипторы: temp/backup/journal не удаляются при неопределённом исходе.
// Каждый syscall проходит IOGate; caller не вызывает этот адаптер в GUI.
type UnixSaveBackend struct {
	gate                                                         IOGate
	parent                                                       *StateDir
	recorder                                                     SaveRecorder
	evidence                                                     SaveEvidence
	temp                                                         *unixSaveTemp
	original                                                     *nativeFile
	originalStat                                                 unix.Stat_t
	owned                                                        []*nativeFile
	ready, checked, armed, attempted, published, durable, closed bool
	checkAttempted, armAttempted                                 bool
	// verifiedVersion удерживает metadata того же inode после полного hash Verify.
	verifiedVersion source.SourceVersion
}

// unixSaveTemp владеет последовательным draft: data, текущие digest/bytes, identity и флаги Sync/Close/отказа.
type unixSaveTemp struct {
	mu                     sync.Mutex
	data                   *StateFile
	digest                 hash.Hash
	bytes                  uint64
	identity               source.FileIdentity
	closed, synced, failed bool
}

// saveIdentity преобразует dev/inode открытого файла в платформенную identity Linux/Darwin.
func saveIdentity(s unix.Stat_t) source.FileIdentity {
	system := "Linux"
	if runtime.GOOS == "darwin" {
		system = "Darwin"
	}
	return source.FileIdentity{System: system, VolumeID: uint64(s.Dev), FileLow: s.Ino}
}

// OpenUnixSave открывает родитель назначения absolute под ctx через gate
// для operationID с обязательным recorder. Возвращает backend только для
// подтверждённых ext4/Btrfs/APFS либо ошибку пути/тома/I/O; ненулевой owner
// при ошибке требует Close/Wait. Temp и оригинал здесь не изменяются.
func OpenUnixSave(ctx context.Context, gate IOGate, absolute string, operationID uint64, recorder SaveRecorder) (*UnixSaveBackend, error) {
	if ctx == nil || gate == nil || recorder == nil || operationID == 0 {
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
	b := &UnixSaveBackend{gate: gate, parent: parent, recorder: recorder, evidence: SaveEvidence{OperationID: operationID, Destination: path, Temp: fmt.Sprintf(".uniedit-save-%016x.tmp", operationID), Backup: fmt.Sprintf(".uniedit-save-%016x.bak", operationID)}}
	if err != nil {
		return b, err
	}
	var stat unix.Stat_t
	if err = b.call(ctx, StatCall, parent.current, func() error { return unix.Fstat(parent.current.fd, &stat) }); err != nil {
		return b, err
	}
	volume, err := sourceVolume(ctx, gate, parent.current, filepath.Dir(path), uint64(stat.Dev))
	if err != nil {
		return b, err
	}
	if volume != source.Ext4 && volume != source.Btrfs && volume != source.APFS {
		return b, ErrSaveAsRequired
	}
	b.ready = true
	return b, nil
}

// call проводит один syscall через gate, сохраняя безопасную ошибку и владение handle.
func (b *UnixSaveBackend) call(ctx context.Context, kind CallKind, file *nativeFile, action func() error) error {
	if b.closed || b.parent == nil || !b.parent.ready || file == nil {
		return ErrClosed
	}
	return safeError(b.gate.Do(ctx, IOCall{Kind: kind, Handle: file.token}, action))
}

// statName наблюдает дочернее имя относительно удерживаемого каталога без следования ссылке.
func (b *UnixSaveBackend) statName(ctx context.Context, name string) (unix.Stat_t, error) {
	var stat unix.Stat_t
	err := b.call(ctx, StatCall, b.parent.current, func() error { return unix.Fstatat(b.parent.current.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) })
	return stat, err
}

// open резервирует/открывает дочерний файл и сохраняет каждый ненулевой owner даже при ошибке.
func (b *UnixSaveBackend) open(ctx context.Context, name string, flags int, mode uint32) (*nativeFile, error) {
	file, err := openNative(ctx, b.gate, b.parent.current.fd, name, flags|unix.O_NONBLOCK, mode)
	if file != nil {
		b.owned = append(b.owned, file)
	}
	return file, safeError(err)
}

// CreateTemp создаёт исключительным образом private draft b под ctx.
// Возвращает SaveTemp для последовательной записи либо ошибку состояния/
// прав/I/O; внутренние partial handles остаются у b до Close/Wait.
func (b *UnixSaveBackend) CreateTemp(ctx context.Context) (SaveTemp, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if !b.ready || b.closed || b.temp != nil {
		return nil, ErrInvalid
	}
	file, err := b.open(ctx, b.evidence.Temp, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if err = b.call(ctx, StatCall, file, func() error { return unix.Fstat(file.fd, &stat) }); err != nil {
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || stat.Uid != uint32(unix.Geteuid()) || stat.Mode&07777 != 0600 {
		return nil, ErrPermissions
	}
	b.temp = &unixSaveTemp{data: &StateFile{gate: b.gate, file: file, ready: true, writable: true}, digest: sha256.New(), identity: saveIdentity(stat)}
	return b.temp, nil
}

// WriteAt добавляет data к f под ctx только по offset текущей длины.
// Возвращает число байтов и ошибку; короткая запись отравляет draft,
// после Sync/Close запись запрещена, hash обновляется только при полном успехе.
func (f *unixSaveTemp) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if ctx == nil {
		return 0, ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.failed || f.synced || offset < 0 || uint64(offset) != f.bytes {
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
func (f *unixSaveTemp) Sync(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.failed {
		return ErrInvalid
	}
	err := f.data.Sync(ctx)
	if err != nil {
		f.failed = true
		return err
	}
	f.synced = true
	return nil
}

// Close выполняет однократное закрытие f под ctx, возвращая ошибку
// аргументов/состояния/ОС. Неуспешный исход сохраняет физическое владение
// до Wait; не означает готовность draft к публикации.
func (f *unixSaveTemp) Close(ctx context.Context) error {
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

// updateTempEvidence принимает identity/длину/hash только после успешных Sync и Close draft.
func (b *UnixSaveBackend) updateTempEvidence() error {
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
func (b *UnixSaveBackend) RecordStage(ctx context.Context, stage SaveStage) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed {
		return ErrClosed
	}
	if err := b.updateTempEvidence(); err != nil {
		return err
	}
	switch stage {
	case SavePrepared:
		if b.evidence.Stage != "" {
			return ErrInvalid
		}
	case SaveVersionChecked:
		if !b.checked || b.evidence.Stage != SavePrepared {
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
	evidence := b.evidence
	evidence.Stage = stage
	if err := b.recorder.RecordSave(ctx, evidence); err != nil {
		return err
	}
	b.evidence = evidence
	return nil
}

// hashFile читает точное число байтов порциями и считает полный SHA-256, отвергая короткое чтение.
func (b *UnixSaveBackend) hashFile(ctx context.Context, file *nativeFile, bytes uint64) ([32]byte, error) {
	var output [32]byte
	digest := sha256.New()
	var buffer [64 << 10]byte
	for offset := uint64(0); offset < bytes; {
		count := min(uint64(len(buffer)), bytes-offset)
		var n int
		err := b.gate.Do(ctx, IOCall{Kind: ReadCall, Handle: file.token, Bytes: uint32(count)}, func() error { var err error; n, err = unix.Pread(file.fd, buffer[:count], int64(offset)); return err })
		if err != nil {
			return output, safeError(err)
		}
		if uint64(n) != count {
			return output, ErrSaveConflict
		}
		_, _ = digest.Write(buffer[:n])
		offset += uint64(n)
	}
	copy(output[:], digest.Sum(nil))
	return output, nil
}

// checkOriginal повторно сверяет имя/удерживаемый inode, права, число ссылок, metadata и полный hash.
func (b *UnixSaveBackend) checkOriginal(ctx context.Context, options SaveOptions, links uint64) error {
	stat, err := b.statName(ctx, filepath.Base(b.evidence.Destination))
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return ErrSaveConflict
		}
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || uint64(stat.Nlink) != links || stat.Uid != uint32(unix.Geteuid()) || stat.Mode&07000 != 0 {
		return ErrSaveAsRequired
	}
	if saveIdentity(stat) != options.Expected.Identity || stat.Size < 0 || uint64(stat.Size) != options.Expected.Size || stat.Mtim.Sec != options.Expected.Modified.Seconds || uint32(stat.Mtim.Nsec) != options.Expected.Modified.Nanoseconds {
		return ErrSaveConflict
	}
	var held unix.Stat_t
	if err = b.call(ctx, StatCall, b.original, func() error { return unix.Fstat(b.original.fd, &held) }); err != nil {
		return err
	}
	if held.Dev != stat.Dev || held.Ino != stat.Ino || held.Mode != stat.Mode || held.Uid != stat.Uid || held.Gid != stat.Gid || held.Nlink != stat.Nlink {
		return ErrSaveConflict
	}
	if b.checked && (stat.Mode != b.originalStat.Mode || stat.Uid != b.originalStat.Uid || stat.Gid != b.originalStat.Gid) {
		return ErrSaveConflict
	}
	var attrs int
	if err = b.call(ctx, PermissionsCall, b.original, func() error { var err error; attrs, err = unix.Flistxattr(b.original.fd, nil); return err }); err != nil {
		return err
	}
	if attrs != 0 {
		return ErrSaveAsRequired
	}
	digest, err := b.hashFile(ctx, b.original, options.Expected.Size)
	if err != nil {
		return err
	}
	if digest != options.Expected.FullHash {
		return ErrSaveConflict
	}
	after, err := b.statName(ctx, filepath.Base(b.evidence.Destination))
	if err != nil {
		return err
	}
	if after.Dev != stat.Dev || after.Ino != stat.Ino || after.Size != stat.Size || after.Mtim != stat.Mtim || after.Mode != stat.Mode || after.Nlink != stat.Nlink || after.Uid != stat.Uid || after.Gid != stat.Gid {
		return ErrSaveConflict
	}
	return nil
}

// CheckDestination сверяет назначение b с options под ctx, включая
// identity, metadata и полный hash существующего файла либо отсутствие
// нового. Возвращает ошибку конфликта/профиля/прав/I/O, не публикуя temp.
func (b *UnixSaveBackend) CheckDestination(ctx context.Context, options SaveOptions) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed || b.checkAttempted || b.evidence.Stage != SavePrepared {
		return ErrInvalid
	}
	if options.Existing && (options.Expected.Validate() != nil || !options.Expected.HasFullHash) || !options.Existing && options.Expected != (source.SourceVersion{}) {
		return ErrInvalid
	}
	b.checkAttempted = true
	if err := b.call(ctx, PermissionsCall, b.parent.current, func() error { return unix.Flock(b.parent.current.fd, unix.LOCK_EX|unix.LOCK_NB) }); err != nil {
		return err
	}
	name := filepath.Base(b.evidence.Destination)
	if !options.Existing {
		if _, err := b.statName(ctx, name); !errors.Is(err, unix.ENOENT) {
			if err == nil {
				return ErrSaveConflict
			}
			return err
		}
	} else {
		file, err := b.open(ctx, name, unix.O_RDONLY, 0)
		if err != nil {
			if errors.Is(err, unix.ENOENT) {
				return ErrSaveConflict
			}
			if errors.Is(err, unix.ELOOP) {
				return ErrSaveAsRequired
			}
			return err
		}
		b.original = file
		if err = b.checkOriginal(ctx, options, 1); err != nil {
			return err
		}
		if err = b.call(ctx, StatCall, file, func() error { return unix.Fstat(file.fd, &b.originalStat) }); err != nil {
			return err
		}
		// Произвольные ACL/xattrs нельзя молча потерять. Этот адаптер принимает только
		// POSIX mode/owner/group; расширенная metadata требует отдельного безопасного пути.
		var attributes int
		if err = b.call(ctx, PermissionsCall, file, func() error { var err error; attributes, err = unix.Flistxattr(file.fd, nil); return err }); err != nil {
			return err
		}
		if attributes != 0 {
			return ErrSaveAsRequired
		}
		if err = b.call(ctx, PermissionsCall, b.parent.current, func() error {
			return unix.Faccessat(b.parent.current.fd, name, unix.W_OK, unix.AT_EACCESS|unix.AT_SYMLINK_NOFOLLOW)
		}); err != nil {
			return err
		}
	}
	b.checked = true
	b.evidence.Options = options
	return nil
}

// ArmPublication готовит сохранение b с options под ctx: проверяет
// кандидат/назначение, backup и metadata, подтверждает barrier и записывает
// armed evidence. Возвращает ошибку до публикации; повтор попытки запрещён.
func (b *UnixSaveBackend) ArmPublication(ctx context.Context, options SaveOptions) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed || b.armAttempted || !b.checked || b.evidence.Stage != SaveVersionChecked || options != b.evidence.Options {
		return ErrInvalid
	}
	b.armAttempted = true
	temp, err := b.open(ctx, b.evidence.Temp, unix.O_RDWR, 0)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err = b.call(ctx, StatCall, temp, func() error { return unix.Fstat(temp.fd, &stat) }); err != nil {
		return err
	}
	if saveIdentity(stat) != b.evidence.TempIdentity || stat.Nlink != 1 || stat.Size < 0 || uint64(stat.Size) != b.evidence.TempBytes {
		return ErrSaveConflict
	}
	mode := uint32(0600)
	if options.Existing {
		if err = b.checkOriginal(ctx, options, 1); err != nil {
			return err
		}
		mode = uint32(b.originalStat.Mode) & 0777
		if err = b.call(ctx, PermissionsCall, temp, func() error { return unix.Fchown(temp.fd, int(b.originalStat.Uid), int(b.originalStat.Gid)) }); err != nil {
			return err
		}
	}
	if err = b.call(ctx, PermissionsCall, temp, func() error { return unix.Fchmod(temp.fd, mode) }); err != nil {
		return err
	}
	// Fchown/Fchmod могли изменить ACL через umask/default ACL. Разрешены только
	// обычные mode bits: отказ происходит до публикации, оригинал остаётся доступен.
	var attrs int
	if err = b.call(ctx, PermissionsCall, temp, func() error { var err error; attrs, err = unix.Flistxattr(temp.fd, nil); return err }); err != nil {
		return err
	}
	if attrs != 0 {
		return ErrSaveAsRequired
	}
	digest, err := b.hashFile(ctx, temp, b.evidence.TempBytes)
	if err != nil {
		return err
	}
	if digest != b.evidence.TempSHA256 {
		return ErrSaveConflict
	}
	if err = b.call(ctx, SyncCall, temp, func() error { return unix.Fsync(temp.fd) }); err != nil {
		return err
	}
	if err = temp.close(ctx, b.gate); err != nil {
		return safeError(err)
	}
	if options.Existing {
		if err = b.copyBackup(ctx, options); err != nil {
			return err
		}
	}
	if err = b.call(ctx, SyncCall, b.parent.current, func() error { return unix.Fsync(b.parent.current.fd) }); err != nil {
		return err
	}
	evidence := b.evidence
	evidence.Armed = true
	if err = b.recorder.RecordSave(ctx, evidence); err != nil {
		return err
	}
	b.evidence = evidence
	b.armed = true
	return nil
}

// Резервная версия автономна: hardlink к прежнему inode остался бы изменяемым
// через чужой ранее открытый fd после rename. Копия ограниченными порциями,
// hash, Sync и повторное чтение не зависят от жизни внешнего writer.
func (b *UnixSaveBackend) copyBackup(ctx context.Context, options SaveOptions) error {
	file, err := b.open(ctx, b.evidence.Backup, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err = b.call(ctx, StatCall, file, func() error { return unix.Fstat(file.fd, &stat) }); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&07777 != 0600 || stat.Uid != uint32(unix.Geteuid()) || stat.Nlink != 1 {
		return ErrPermissions
	}
	identity := saveIdentity(stat)
	var buffer [64 << 10]byte
	digest := sha256.New()
	for offset := uint64(0); offset < options.Expected.Size; {
		count := min(uint64(len(buffer)), options.Expected.Size-offset)
		var n int
		if err = b.gate.Do(ctx, IOCall{Kind: ReadCall, Handle: b.original.token, Bytes: uint32(count)}, func() error {
			var err error
			n, err = unix.Pread(b.original.fd, buffer[:count], int64(offset))
			return err
		}); err != nil {
			return safeError(err)
		}
		if uint64(n) != count {
			return ErrSaveConflict
		}
		if err = b.gate.Do(ctx, IOCall{Kind: WriteCall, Handle: file.token, Bytes: uint32(count)}, func() error { var err error; n, err = unix.Pwrite(file.fd, buffer[:count], int64(offset)); return err }); err != nil {
			return safeError(err)
		}
		if uint64(n) != count {
			return io.ErrShortWrite
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
	}
	var copied [32]byte
	copy(copied[:], digest.Sum(nil))
	if copied != options.Expected.FullHash {
		return ErrSaveConflict
	}
	if err = b.call(ctx, SyncCall, file, func() error { return unix.Fsync(file.fd) }); err != nil {
		return err
	}
	actual, err := b.hashFile(ctx, file, options.Expected.Size)
	if err != nil {
		return err
	}
	if actual != copied {
		return ErrSaveConflict
	}
	named, err := b.statName(ctx, b.evidence.Backup)
	if err != nil {
		return err
	}
	if saveIdentity(named) != identity || named.Size < 0 || uint64(named.Size) != options.Expected.Size || named.Nlink != 1 || named.Mode&07777 != 0600 {
		return ErrSaveConflict
	}
	if err = b.checkOriginal(ctx, options, 1); err != nil {
		return err
	}
	if err = file.close(ctx, b.gate); err != nil {
		return safeError(err)
	}
	b.evidence.BackupIdentity = identity
	return nil
}

// Publish выполняет единственную попытку изменения имён b по options
// под ctx. Возвращает SavePublication и ошибку отдельно: Unknown требует
// обследования, Published с ошибкой всё равно означает изменение имён.
// Устойчивость и точный hash подтверждаются последующими методами.
func (b *UnixSaveBackend) Publish(ctx context.Context, options SaveOptions) (SavePublication, error) {
	if ctx == nil {
		return SaveNotPublished, ErrInvalid
	}
	if b.closed || !b.armed || b.attempted || options != b.evidence.Options {
		return SaveNotPublished, ErrInvalid
	}
	if options.Existing {
		if err := b.checkOriginal(ctx, options, 1); err != nil {
			return SaveNotPublished, err
		}
	}
	kind := LinkCall
	if options.Existing {
		kind = RenameCall
	}
	attempted, published := false, false
	err := b.gate.Do(ctx, IOCall{Kind: kind, Handle: b.parent.current.token, Publishing: true}, func() error {
		attempted = true
		b.attempted = true
		var err error
		if options.Existing {
			err = unix.Renameat(b.parent.current.fd, b.evidence.Temp, b.parent.current.fd, filepath.Base(b.evidence.Destination))
		} else {
			err = unix.Linkat(b.parent.current.fd, b.evidence.Temp, b.parent.current.fd, filepath.Base(b.evidence.Destination), 0)
		}
		published = err == nil
		b.published = published
		return err
	})
	if !attempted {
		return SaveNotPublished, safeError(err)
	}
	if !published {
		if !options.Existing && errors.Is(err, unix.EEXIST) {
			return SaveNotPublished, ErrSaveConflict
		}
		return SavePublicationUnknown, safeError(err)
	}
	if err != nil {
		return SavePublished, safeError(err)
	}
	if !options.Existing {
		if err = b.call(ctx, UnlinkCall, b.parent.current, func() error { return unix.Unlinkat(b.parent.current.fd, b.evidence.Temp, 0) }); err != nil {
			return SavePublished, err
		}
	}
	return SavePublished, nil
}

// VerifyPublished перечитывает опубликованный файл b под ctx и сверяет
// identity/размер/metadata/полный hash с temp. Возвращает ошибку состояния,
// конфликта/профиля/I/O; до успеха PublishedVersion не подтверждена.
func (b *UnixSaveBackend) VerifyPublished(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed || !b.published {
		return ErrInvalid
	}
	b.verifiedVersion = source.SourceVersion{}
	file, err := b.open(ctx, filepath.Base(b.evidence.Destination), unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err = b.call(ctx, StatCall, file, func() error { return unix.Fstat(file.fd, &stat) }); err != nil {
		return err
	}
	mode := uint32(0600)
	if b.evidence.Options.Existing {
		mode = uint32(b.originalStat.Mode) & 0777
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || saveIdentity(stat) != b.evidence.TempIdentity || uint32(stat.Mode)&07777 != mode || stat.Size < 0 || uint64(stat.Size) != b.evidence.TempBytes {
		return ErrSaveConflict
	}
	if b.evidence.Options.Existing && (stat.Uid != b.originalStat.Uid || stat.Gid != b.originalStat.Gid) {
		return ErrPermissions
	}
	digest, err := b.hashFile(ctx, file, b.evidence.TempBytes)
	if err != nil {
		return err
	}
	if digest != b.evidence.TempSHA256 {
		return ErrSaveConflict
	}
	after, err := b.statName(ctx, filepath.Base(b.evidence.Destination))
	if err != nil {
		return err
	}
	if after.Dev != stat.Dev || after.Ino != stat.Ino || after.Size != stat.Size || after.Mtim != stat.Mtim || after.Mode != stat.Mode || after.Nlink != stat.Nlink || after.Uid != stat.Uid || after.Gid != stat.Gid {
		return ErrSaveConflict
	}
	if err = file.close(ctx, b.gate); err != nil {
		return safeError(err)
	}
	generation := uint64(1)
	if b.evidence.Options.Existing {
		generation = b.evidence.Options.Expected.Generation
	}
	b.verifiedVersion = source.SourceVersion{Generation: generation, Identity: saveIdentity(stat), Size: uint64(stat.Size), Modified: source.Timestamp{Seconds: stat.Mtim.Sec, Nanoseconds: uint32(stat.Mtim.Nsec)}, HasFullHash: true, FullHash: digest}
	return nil
}

// PublishedVersion возвращает (version, true) только после полного Verify,
// directory Sync и durable manifest. При незавершённом Save возвращает нули/false.
// Файловых вызовов нет; более поздняя внешняя запись обнаруживается следующим Save.
func (b *UnixSaveBackend) PublishedVersion() (source.SourceVersion, bool) {
	if b == nil || !b.durable || b.evidence.Stage != SaveDurable || b.verifiedVersion.Validate() != nil {
		return source.SourceVersion{}, false
	}
	return b.verifiedVersion, true
}

// SyncPublication подтверждает barrier опубликованных имён b под ctx.
// Возвращает ошибку состояния/I/O; только успех разрешает этап SaveDurable,
// сам durable journal этап записывается отдельно через RecordStage.
func (b *UnixSaveBackend) SyncPublication(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	if b.closed || !b.published || b.verifiedVersion.Validate() != nil {
		return ErrInvalid
	}
	err := b.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: b.parent.current.token, ConfirmsDurability: true}, func() error { return unix.Fsync(b.parent.current.fd) })
	if err != nil {
		return safeError(err)
	}
	b.durable = true
	return nil
}

// Close закрывает все принадлежащие b handles под ctx и возвращает
// объединённые ошибки. Temp/backup/журнал не удаляются; ошибка не заменяет
// физический Wait и не разрешает повторить неоднозначную публикацию.
func (b *UnixSaveBackend) Close(ctx context.Context) error {
	if b == nil || ctx == nil {
		return ErrInvalid
	}
	var failures []error
	for _, file := range b.owned {
		if err := file.close(ctx, b.gate); err != nil {
			failures = append(failures, err)
		}
	}
	if b.parent != nil {
		if err := b.parent.Close(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	b.closed = true
	return safeError(errors.Join(failures...))
}
