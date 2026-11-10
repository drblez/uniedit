package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"io"
	"math"
	"path/filepath"
)

// exportTargetInfo содержит только общие свойства stat, без OS ABI структуры.
type exportTargetInfo struct {
	identity                    source.FileIdentity
	bytes                       int64
	links                       uint64
	regular, directory, private bool
}

// nativeExportTarget держит parent/private transaction/file capabilities одного
// экспорта. Текст не передаётся через paths; каждый файловый syscall проходит gate.
type nativeExportTarget struct {
	// physicalDirectory — проверенный Unix путь либо стабильный Windows GUID путь.
	physicalDirectory   string
	gate                IOGate
	parent, transaction *StateDir
	file                *StateFile
	// lease удерживает exclusive OS lock до закрытия всех остальных handles/Wait.
	lease         *StateFile
	leaseName     ObjectName
	leaseIdentity source.FileIdentity
	// owned удерживает также inspection handles при ошибке/отмене их Close.
	owned []*nativeFile
	// inspections сохраняет directory handles при неподтверждённом Close проверки пути.
	inspections                                         []*StateDir
	destination, transactionName                        string
	evidence                                            ExportTargetEvidence
	publication, attempted, verified, closed, discarded bool
	// ready разрешает методы только после успешного открытия/OS lease.
	ready      bool
	closeError error
}

// call проводит один файловый syscall открытого handle через deadline gate.
func (b *nativeExportTarget) call(ctx context.Context, kind CallKind, file *nativeFile, action func() error) error {
	if b.closed || file == nil {
		return ErrClosed
	}
	return safeError(b.gate.Do(ctx, IOCall{Kind: kind, Handle: file.token}, action))
}

// initLease запрещает второму owner открывать temp живого/зависшего процесса.
// Это неблокирующий OS lock, а не предположение по возрасту служебного файла.
func (b *nativeExportTarget) initLease(ctx context.Context, exportID uint64, fresh bool) error {
	b.leaseName = ObjectName{Kind: ExportObject, ID: exportID, Generation: 1}
	mode := ReadWrite
	if fresh {
		mode = CreateNew
	}
	file, err := b.transaction.OpenObject(ctx, b.leaseName, mode)
	// Cleanup мог завершить unlink lease до crash перед rmdir. Только режим
	// обследования с уже проверенной identity private каталога создаёт новый lock.
	if file == nil && !fresh && b.publication && exportTargetNotFound(err) {
		file, err = b.transaction.OpenObject(ctx, b.leaseName, CreateNew)
	}
	if file != nil {
		b.lease = file
		b.owned = append(b.owned, file.file)
	}
	if err != nil {
		return errors.Join(ErrExportTargetConflict, err)
	}
	stat, err := b.stat(ctx, file.file)
	if err != nil {
		return err
	}
	b.leaseIdentity = stat.identity
	if err = file.LockSession(ctx); err != nil {
		return errors.Join(ErrExportTargetConflict, err)
	}
	return nil
}

// checkDirectories доказывает принадлежность имени private каталога и parent fd.
func (b *nativeExportTarget) checkDirectories(ctx context.Context) error {
	if !b.ready || b.closed || b.discarded || b.parent == nil || b.transaction == nil || !b.transaction.ready {
		return ErrClosed
	}
	parent, err := b.stat(ctx, b.parent.current)
	if err != nil {
		return err
	}
	if parent.identity != b.evidence.Directory {
		return ErrExportTargetConflict
	}
	transaction, err := b.statName(ctx, b.parent, b.transactionName)
	if err != nil {
		return errors.Join(ErrExportTargetConflict, err)
	}
	if !transaction.directory || !transaction.private || transaction.identity != b.evidence.TransactionDirectory {
		return ErrExportTargetConflict
	}
	return nil
}

// checkTemp проверяет имя/inode/права; два links допустимы только после публикации.
func (b *nativeExportTarget) checkTemp(ctx context.Context, published bool) (exportTargetInfo, error) {
	if err := b.checkDirectories(ctx); err != nil {
		return exportTargetInfo{}, err
	}
	stat, err := b.statName(ctx, b.transaction, "output.tmp")
	if err != nil {
		return stat, err
	}
	if !stat.regular || !stat.private || stat.bytes < 0 || stat.identity != b.evidence.Temp || stat.links != 1 && !(published && stat.links == 2) {
		return stat, ErrExportTargetConflict
	}
	return stat, nil
}

// Objects возвращает текущий размер собственного temp, проверяя все identities.
// ctx задаёт сроки stat; hash здесь не пересчитывается и остаётся нулевым.
func (b *nativeExportTarget) Objects(ctx context.Context) (ExportTargetEvidence, error) {
	stat, err := b.checkTemp(ctx, b.publication)
	if err != nil {
		return ExportTargetEvidence{}, err
	}
	point := b.evidence
	point.Bytes = uint64(stat.bytes)
	point.SHA256 = [32]byte{}
	return point, nil
}

// ReadAt читает собственный открытый temp; ctx/offset/data подчиняются общему port.
// Возвращает bytes/ошибку и не меняет файловую позицию.
func (b *nativeExportTarget) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if b.file == nil || b.closed {
		return 0, ErrClosed
	}
	return b.file.ReadAt(ctx, data, offset)
}

// WriteAt проверяет inode до bounded записи; после CloseTemp запись запрещена.
// Возвращает число записанных bytes либо ошибку gate/принадлежности/диапазона.
func (b *nativeExportTarget) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if b.file == nil || b.closed {
		return 0, ErrClosed
	}
	if _, err := b.checkTemp(ctx, false); err != nil {
		return 0, err
	}
	return b.file.WriteAt(ctx, data, offset)
}

// Shrink уменьшает только собственный открытый temp; length — bytes с нуля.
// ctx управляет stat/truncate; ошибка не разрешает повтор неизвестного I/O.
func (b *nativeExportTarget) Shrink(ctx context.Context, length uint64) error {
	if b.file == nil || b.closed {
		return ErrClosed
	}
	if _, err := b.checkTemp(ctx, false); err != nil {
		return err
	}
	return b.file.Shrink(ctx, length)
}

// Sync закрепляет temp, его имя в private каталоге и имя private каталога в parent.
// ctx задаёт отдельные I/O сроки; при отказе caller не продвигает checkpoint.
func (b *nativeExportTarget) Sync(ctx context.Context) error {
	if b.file == nil || b.closed {
		return ErrClosed
	}
	if _, err := b.checkTemp(ctx, false); err != nil {
		return err
	}
	if err := b.file.Sync(ctx); err != nil {
		return err
	}
	if b.lease != nil {
		if err := b.lease.Sync(ctx); err != nil {
			return err
		}
	}
	if err := b.transaction.Sync(ctx); err != nil {
		return err
	}
	return b.parent.Sync(ctx)
}

// CloseTemp подтверждает закрытие writable handle, сохраняя файл для resume.
// Повтор после успешного Close идемпотентен; ошибка не теряет owned handle.
func (b *nativeExportTarget) CloseTemp(ctx context.Context) error {
	if b.file == nil {
		return nil
	}
	if err := b.file.Close(ctx); err != nil {
		return err
	}
	b.file = nil
	return nil
}

// verifyFile сверяет identity/длину/полный SHA через bounded reads того же fd.
func (b *nativeExportTarget) verifyFile(ctx context.Context, parent *StateDir, name string, evidence ExportTargetEvidence) (failure error) {
	file, err := b.openRead(ctx, parent, name)
	if file != nil {
		defer func() { failure = errors.Join(failure, file.Close(ctx)) }()
	}
	if err != nil {
		return err
	}
	stat, err := b.stat(ctx, file.file)
	if err != nil {
		return err
	}
	if !stat.regular || stat.bytes < 0 || stat.identity != evidence.Temp || uint64(stat.bytes) != evidence.Bytes {
		return ErrExportTargetConflict
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < evidence.Bytes; {
		count := min(uint64(len(buffer)), evidence.Bytes-offset)
		n, err := file.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if uint64(n) != count {
			return ErrExportTargetConflict
		}
		_, _ = hash.Write(buffer[:n])
		offset += uint64(n)
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	if digest != evidence.SHA256 {
		return ErrExportTargetConflict
	}
	return nil
}

// sameEvidence запрещает чужие identities/неестественные offsets до изменения имён.
func (b *nativeExportTarget) sameEvidence(evidence ExportTargetEvidence) bool {
	return evidence.Directory == b.evidence.Directory && evidence.TransactionDirectory == b.evidence.TransactionDirectory && evidence.Temp == b.evidence.Temp && evidence.Bytes <= math.MaxInt64 && evidence.SHA256 != [32]byte{}
}

// checkParentPath проверяет, что текущий путь по-прежнему адресует pinned parent;
// новый каталог/ссылка не получают публикацию только из-за совпадения имени.
func (b *nativeExportTarget) checkParentPath(ctx context.Context) (failure error) {
	dir, err := openStateRoot(ctx, b.gate, filepath.Dir(b.destination), false, false)
	if dir != nil {
		b.inspections = append(b.inspections, dir)
		defer func() { failure = errors.Join(failure, dir.Close(ctx)) }()
	}
	if err != nil {
		return errors.Join(ErrExportTargetConflict, err)
	}
	stat, err := b.stat(ctx, dir.current)
	if err != nil {
		return err
	}
	if stat.identity != b.evidence.Directory {
		return ErrExportTargetConflict
	}
	return nil
}

// Publish выполняет Linkat без замены имени, только после CloseTemp/полного SHA.
// ctx задаёт публикационный gate; возвращаемый исход различает отсутствие/успех/неизвестность.
func (b *nativeExportTarget) Publish(ctx context.Context, evidence ExportTargetEvidence) (SavePublication, error) {
	if !b.ready || b.closed || b.file != nil || b.attempted || !b.sameEvidence(evidence) {
		return SaveNotPublished, ErrExportTargetConflict
	}
	if _, err := b.checkTemp(ctx, false); err != nil {
		return SaveNotPublished, err
	}
	if err := b.checkParentPath(ctx); err != nil {
		return SaveNotPublished, err
	}
	if _, err := b.statName(ctx, b.parent, filepath.Base(b.destination)); err == nil || !exportTargetNotFound(err) {
		return SaveNotPublished, errors.Join(ErrExportTargetConflict, err)
	}
	if err := b.verifyFile(ctx, b.transaction, "output.tmp", evidence); err != nil {
		return SaveNotPublished, err
	}
	attempted, published, err := b.linkTemp(ctx)
	if published {
		b.publication = true
		b.verified = true
		b.evidence = evidence
		return SavePublished, safeError(err)
	}
	if !attempted {
		return SaveNotPublished, safeError(err)
	}
	if exportTargetExists(err) {
		return SaveNotPublished, ErrExportTargetConflict
	}
	return SavePublicationUnknown, safeError(err)
}

// Published доказывает полный результат либо доказанно отсутствующее назначение
// вместе с сохранным полным temp. Чужой/symlink destination даёт конфликт.
func (b *nativeExportTarget) Published(ctx context.Context, evidence ExportTargetEvidence) (bool, error) {
	if !b.ready || b.closed || !b.sameEvidence(evidence) {
		return false, ErrExportTargetConflict
	}
	if err := b.checkParentPath(ctx); err != nil {
		return false, err
	}
	stat, err := b.statName(ctx, b.parent, filepath.Base(b.destination))
	if exportTargetNotFound(err) {
		if _, err = b.checkTemp(ctx, false); err != nil {
			return false, err
		}
		return false, b.verifyFile(ctx, b.transaction, "output.tmp", evidence)
	}
	if err != nil {
		return false, err
	}
	if !stat.regular || stat.identity != evidence.Temp {
		return false, ErrExportTargetConflict
	}
	if err = b.verifyFile(ctx, b.parent, filepath.Base(b.destination), evidence); err != nil {
		return false, err
	}
	b.evidence = evidence
	b.publication, b.verified = true, true
	return true, nil
}

// SyncPublished закрепляет проверенный published файл и parent directory.
// ctx задаёт I/O deadline; вызов без успешного Published запрещён.
func (b *nativeExportTarget) SyncPublished(ctx context.Context) (failure error) {
	if !b.verified || b.closed {
		return ErrInvalid
	}
	if err := b.checkParentPath(ctx); err != nil {
		return err
	}
	if err := b.verifyFile(ctx, b.parent, filepath.Base(b.destination), b.evidence); err != nil {
		return err
	}
	// Handle для Sync открывается openSync, а не openRead: Windows FlushFileBuffers
	// отказывает с ERROR_ACCESS_DENIED на handle без права записи.
	file, err := b.openSync(ctx, b.parent, filepath.Base(b.destination))
	if file != nil {
		defer func() { failure = errors.Join(failure, file.Close(ctx)) }()
	}
	if err != nil {
		return err
	}
	stat, err := b.stat(ctx, file.file)
	if err != nil {
		return err
	}
	if stat.identity != b.evidence.Temp {
		return ErrExportTargetConflict
	}
	if err = file.Sync(ctx); err != nil {
		return err
	}
	return b.parent.syncDirectory(ctx, true)
}

// DiscardOwn удаляет только доказанные private temp/transaction, не destination.
// После публикации допускается вторая hardlink ссылка на уже проверенный файл.
func (b *nativeExportTarget) DiscardOwn(ctx context.Context, evidence ExportTargetEvidence) error {
	if b.discarded {
		return nil
	}
	if !b.sameEvidence(evidence) {
		return ErrExportTargetConflict
	}
	if err := b.checkParentPath(ctx); err != nil {
		return err
	}
	// Обследуем неопределённую публикацию, но никогда не удаляем destination.
	// Чужой обычный файл допустим при явном отказе от собственного temp.
	if b.publication {
		stat, err := b.statName(ctx, b.parent, filepath.Base(b.destination))
		if err != nil && !exportTargetNotFound(err) {
			return err
		}
		if err == nil && stat.identity == evidence.Temp {
			if err = b.verifyFile(ctx, b.parent, filepath.Base(b.destination), evidence); err != nil {
				return err
			}
			b.verified = true
		}
	}
	if err := b.CloseTemp(ctx); err != nil {
		return err
	}
	if b.transaction == nil && b.publication {
		if _, err := b.statName(ctx, b.parent, b.transactionName); exportTargetNotFound(err) {
			b.discarded = true
			return nil
		} else {
			return errors.Join(ErrExportTargetConflict, err)
		}
	}
	if _, err := b.checkTemp(ctx, b.publication); err != nil {
		if !b.publication || !exportTargetNotFound(err) {
			return err
		}
		if err = b.checkDirectories(ctx); err != nil {
			return err
		}
	} else {
		if err := b.removeTemp(ctx); err != nil {
			return err
		}
	}
	if err := b.transaction.Sync(ctx); err != nil {
		return err
	}
	if b.lease != nil {
		if err := b.lease.Close(ctx); err != nil {
			return err
		}
		if err := b.removeLease(ctx); err != nil {
			return err
		}
		if err := b.transaction.Sync(ctx); err != nil {
			return err
		}
	}
	if err := b.transaction.Close(ctx); err != nil {
		return err
	}
	if err := b.removeTransaction(ctx); err != nil {
		return err
	}
	if err := b.parent.Sync(ctx); err != nil {
		return err
	}
	b.discarded = true
	return nil
}

// Close освобождает все принадлежащие handle; данные остаются для обследования.
// ctx ограничивает Close, повтор возвращает прежний исход, не обещая физический Wait.
func (b *nativeExportTarget) Close(ctx context.Context) error {
	if b.closed {
		return b.closeError
	}
	var failure error
	for _, file := range b.owned {
		if b.lease != nil && file == b.lease.file {
			continue
		}
		failure = errors.Join(failure, file.close(ctx, b.gate))
	}
	for _, dir := range b.inspections {
		failure = errors.Join(failure, dir.Close(ctx))
	}
	if b.transaction != nil {
		failure = errors.Join(failure, b.transaction.Close(ctx))
	}
	if b.parent != nil {
		failure = errors.Join(failure, b.parent.Close(ctx))
	}
	if failure == nil && b.lease != nil {
		failure = b.lease.Close(ctx)
	}
	b.closed, b.closeError = true, failure
	return failure
}
