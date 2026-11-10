package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ErrSaveJournalCorrupt — повреждён manifest сохранения.
var ErrSaveJournalCorrupt = errors.New("повреждён manifest сохранения")

// ErrSaveJournalTruncated — неполный хвост manifest сохранения.
var ErrSaveJournalTruncated = errors.New("неполный хвост manifest сохранения")

// ErrSaveJournalSchema — неподдерживаемая схема manifest сохранения.
var ErrSaveJournalSchema = errors.New("неподдерживаемая схема manifest сохранения")

// saveEnvelopeBytes — фиксированная длина заголовка append-only UESR записи.
const saveEnvelopeBytes = 96

// saveMetadataBytes ограничивает только фиксированную metadata schema 1, не потоковые пути/текст.
const saveMetadataBytes = 8192 // Верхняя граница фиксированных schema-1 struct, не путей/текста.

// SaveBinding удерживает Document и Root/History/Catalogue одного
// RecoveryGeneration для Save. NewSourceID связывает новый источник после
// успеха; Options содержит ожидаемую версию/режим публикации.
type SaveBinding struct {
	Document                 document.DocumentSnapshot
	Root, History, Catalogue document.PageRef
	RecoveryGeneration       uint64
	NewSourceID              uint64
	Options                  platform.SaveOptions
}

// Validate проверяет версии/refs b, ожидаемый hash существующего источника
// и NewSourceID нового binding. Возвращает ErrInvalid либо nil; файлы не открывает.
func (b SaveBinding) Validate() error {
	d := b.Document
	if d.ID == 0 || d.RootID == 0 || d.HistoryID == 0 || d.Revision == 0 || d.SaveRevision == 0 || d.SaveRevision > d.Revision || !d.Mode.Valid() || !d.Recovery.Valid() || d.Format.Validate() != nil || !validRef(b.Root) || !validRef(b.History) || !validRef(b.Catalogue) || b.Root.ID != uint64(d.RootID) || b.RecoveryGeneration == 0 {
		return document.ErrInvalid
	}
	if b.Options.Existing {
		if b.Options.Expected.Validate() != nil || !b.Options.Expected.HasFullHash {
			return document.ErrInvalid
		}
	} else if b.Options.Expected != (source.SourceVersion{}) {
		return document.ErrInvalid
	}
	if (d.SourceID == 0 || !b.Options.Existing) && b.NewSourceID == 0 || b.NewSourceID != 0 && b.NewSourceID == d.SourceID {
		return document.ErrInvalid
	}
	return nil
}

// savePaths отделяет пять потоковых путей публикации от фиксированной metadata.
func savePaths(e platform.SaveEvidence) [5]string {
	return [5]string{e.Destination, e.Temp, e.Backup, e.PhysicalDirectory, e.ReplacementBackup}
}

// saveCore очищает все пути для безопасного фиксированного кодирования evidence.
func saveCore(e platform.SaveEvidence) platform.SaveEvidence {
	e.Destination = ""
	e.Temp = ""
	e.Backup = ""
	e.PhysicalDirectory = ""
	e.ReplacementBackup = ""
	return e
}

// validSaveTransition проверяет неизменные identity/hash и допустимый следующий этап, включая arming.
func validSaveTransition(before, after platform.SaveEvidence) bool {
	if before.OperationID == 0 {
		return after.Stage == platform.SavePrepared && !after.Armed
	}
	if before.OperationID != after.OperationID || before.TempIdentity != after.TempIdentity || before.TempBytes != after.TempBytes || before.TempSHA256 != after.TempSHA256 || before.TransactionDirectoryIdentity != after.TransactionDirectoryIdentity {
		return false
	}
	if before.Stage != platform.SavePrepared && before.MetadataSHA256 != after.MetadataSHA256 {
		return false
	}
	if !(!before.Armed && after.Armed) && before.BackupIdentity != after.BackupIdentity {
		return false
	}
	switch before.Stage {
	case platform.SavePrepared:
		return after.Stage == platform.SaveVersionChecked && !after.Armed
	case platform.SaveVersionChecked:
		if !before.Armed {
			return after.Stage == platform.SaveVersionChecked && after.Armed
		}
		return after.Stage == platform.SavePublishedStage && after.Armed
	case platform.SavePublishedStage:
		return after.Stage == platform.SaveDurable && after.Armed
	}
	return false
}

// validSaveCore сверяет evidence с binding, identity и обязательными Windows метаданными.
func validSaveCore(e platform.SaveEvidence, binding SaveBinding) bool {
	if e != saveCore(e) || e.OperationID == 0 || e.Options != binding.Options || e.TempIdentity.Validate() != nil || e.TempBytes > math.MaxInt64 || e.TempSHA256 == ([32]byte{}) {
		return false
	}
	if e.BackupIdentity != (source.FileIdentity{}) && e.BackupIdentity.Validate() != nil {
		return false
	}
	if e.Armed && e.Options.Existing && e.BackupIdentity == (source.FileIdentity{}) {
		return false
	}
	if e.TempIdentity.System == "Windows" && (e.TransactionDirectoryIdentity.Validate() != nil || e.MetadataSHA256 == ([32]byte{})) {
		return false
	}
	if e.TransactionDirectoryIdentity != (source.FileIdentity{}) && e.TransactionDirectoryIdentity.Validate() != nil {
		return false
	}
	for _, identity := range []source.FileIdentity{e.BackupIdentity, e.TransactionDirectoryIdentity} {
		if identity != (source.FileIdentity{}) && (identity.System != e.TempIdentity.System || identity.VolumeID != e.TempIdentity.VolumeID) {
			return false
		}
	}
	return true
}

// SaveJournal пишет append-only UESR envelopes с независимым UESM record внутри.
// Существующие Manifest CRC/SHA/streaming fields переиспользуются без второго codec.
// Одна операция/один writer; ошибка после начала записи отравляет экземпляр.
type SaveJournal struct {
	backend                     document.PageBackend
	operation, sequence, offset uint64
	binding                     SaveBinding
	previous                    [32]byte
	last                        platform.SaveEvidence
	failed                      bool
	pathSHA                     [5][32]byte
}

// syncName подтверждает durable имя нового private файла через State directory
// barrier. Отсутствующая/неуспешная barrier не разрешает использовать journal.
func CreateSaveJournal(ctx context.Context, backend document.PageBackend, operation uint64, binding SaveBinding, syncName func(context.Context) error) (*SaveJournal, error) {
	if ctx == nil || backend == nil || operation == 0 || syncName == nil || binding.Validate() != nil {
		return nil, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != 0 {
		return nil, document.ErrInvalid
	}
	if err = backend.Sync(ctx); err != nil {
		return nil, err
	}
	if err = syncName(ctx); err != nil {
		return nil, err
	}
	return &SaveJournal{backend: backend, operation: operation, binding: binding}, nil
}

// saveEnvelope кодирует operation/sequence/length, hash прежней записи и SHA-256 заголовка.
func saveEnvelope(operation, sequence, length uint64, previous [32]byte) [saveEnvelopeBytes]byte {
	var out [saveEnvelopeBytes]byte
	copy(out[:4], "UESR")
	binary.LittleEndian.PutUint16(out[4:6], 1)
	binary.LittleEndian.PutUint64(out[8:16], operation)
	binary.LittleEndian.PutUint64(out[16:24], sequence)
	binary.LittleEndian.PutUint64(out[24:32], length)
	copy(out[32:64], previous[:])
	sum := sha256.Sum256(out[:64])
	copy(out[64:], sum[:])
	return out
}

// saveSection представляет bounded view записи manifest внутри append-only SaveJournal.
type saveSection struct {
	backend     document.PageBackend
	base, limit uint64
}

// Size возвращает доступные байты s под ctx, ограниченные limit.
// Возвращает ошибку backend либо ErrSaveJournalCorrupt, если base вне файла.
func (s saveSection) Size(ctx context.Context) (uint64, error) {
	size, err := s.backend.Size(ctx)
	if err != nil {
		return 0, err
	}
	if size < s.base {
		return 0, ErrSaveJournalCorrupt
	}
	return min(size-s.base, s.limit), nil
}

// Sync передаёт barrier всему backend s под ctx и возвращает его ошибку.
// Частичный view не ослабляет гарантию устойчивости физического файла.
func (s saveSection) Sync(ctx context.Context) error { return s.backend.Sync(ctx) }

// ReadAt читает под ctx из s в data по относительному byte offset.
// Возвращает число байтов и ошибку backend/io.EOF либо ErrInvalid для
// недопустимой координаты; граница limit не пересекается.
func (s saveSection) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 || uint64(offset) > s.limit || s.base > math.MaxInt64-uint64(offset) {
		return 0, document.ErrInvalid
	}
	length := min(uint64(len(data)), s.limit-uint64(offset))
	n, err := s.backend.ReadAt(ctx, data[:length], int64(s.base+uint64(offset)))
	if err == nil && length < uint64(len(data)) {
		err = io.EOF
	}
	return n, err
}

// WriteAt пишет data под ctx в s по относительному byte offset.
// Возвращает число байтов и ошибку backend; диапазон вне limit/MaxInt64
// отклоняется с ErrInvalid до записи.
func (s saveSection) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 || uint64(offset) > s.limit || uint64(len(data)) > s.limit-uint64(offset) || s.base > math.MaxInt64-uint64(offset) {
		return 0, document.ErrInvalid
	}
	return s.backend.WriteAt(ctx, data, int64(s.base+uint64(offset)))
}

// RecordSave добавляет этап e в j под ctx с неизменными путями и binding.
// Возвращает ошибку проверки перехода/пути/I/O/Sync; частичная попытка
// отравляет writer. Только полный подтверждённый record меняет last/sequence.
func (j *SaveJournal) RecordSave(ctx context.Context, e platform.SaveEvidence) (failure error) {
	if j == nil || ctx == nil || j.failed {
		return document.ErrInvalid
	}
	if e.Stage == platform.SavePrepared && e.Options == (platform.SaveOptions{}) {
		e.Options = j.binding.Options
	}
	core := saveCore(e)
	if e.OperationID != j.operation || !validSaveCore(core, j.binding) || !validSaveTransition(j.last, core) || j.sequence == math.MaxUint64 {
		return document.ErrInvalid
	}
	paths := savePaths(e)
	if j.sequence != 0 {
		for i, path := range paths {
			if savePathSHA(path) != j.pathSHA[i] {
				return document.ErrStale
			}
		}
	}
	for i, path := range paths {
		if (i < 3 || e.TempIdentity.System == "Windows") && path == "" {
			return document.ErrInvalid
		}
		if !utf8.ValidString(path) || strings.IndexByte(path, 0) >= 0 {
			return source.ErrInvalidPath
		}
	}
	binding, err := json.Marshal(j.binding)
	if err != nil {
		return err
	}
	metadata, err := json.Marshal(core)
	if err != nil {
		return err
	}
	if len(binding) > saveMetadataBytes || len(metadata) > saveMetadataBytes {
		return document.ErrInvalid
	}
	pages := uint64(3) // Begin, Commit, footer.
	for _, size := range []int{len(binding), len(metadata), len(paths[0]), len(paths[1]), len(paths[2]), len(paths[3]), len(paths[4])} {
		fields := max(uint64(1), (uint64(size)+manifestPayloadBytes-1)/manifestPayloadBytes)
		if fields > math.MaxUint64-pages {
			return document.ErrOverflow
		}
		pages += fields
	}
	if pages > (math.MaxInt64-manifestHeaderBytes)/manifestPageBytes {
		return document.ErrOverflow
	}
	length := uint64(manifestHeaderBytes) + pages*manifestPageBytes
	if j.offset > math.MaxInt64-saveEnvelopeBytes || length > math.MaxInt64-j.offset-saveEnvelopeBytes {
		return document.ErrOverflow
	}
	size, err := j.backend.Size(ctx)
	if err != nil {
		return err
	}
	if size != j.offset {
		j.failed = true
		return document.ErrStale
	}
	attempted := false
	defer func() {
		if attempted && failure != nil {
			j.failed = true
		}
	}()
	header := saveEnvelope(j.operation, j.sequence+1, length, j.previous)
	attempted = true
	n, err := j.backend.WriteAt(ctx, header[:], int64(j.offset))
	if err != nil {
		return err
	}
	if n != len(header) {
		return io.ErrShortWrite
	}
	section := saveSection{backend: j.backend, base: j.offset + saveEnvelopeBytes, limit: length}
	writer, err := CreateManifest(ctx, section, ManifestHeader{Generation: j.sequence + 1, Extra: [48]byte{'S', 'A', 'V', 'E', 1}})
	if err != nil {
		return err
	}
	if err = writer.BeginDocument(ctx, j.operation); err != nil {
		return err
	}
	if err = writer.WriteFieldBytes(ctx, 1, binding); err != nil {
		return err
	}
	if err = writer.WriteFieldBytes(ctx, 2, metadata); err != nil {
		return err
	}
	for i, path := range paths {
		tag := uint32(i + 3)
		if path == "" {
			err = writer.WriteFieldBytes(ctx, tag, nil)
		} else {
			for offset := 0; offset < len(path); {
				count := min(manifestPayloadBytes, len(path)-offset)
				if err = writer.WriteFieldChunk(ctx, tag, uint64(offset), []byte(path[offset:offset+count]), offset+count == len(path)); err != nil {
					break
				}
				offset += count
			}
		}
		if err != nil {
			return err
		}
	}
	if err = writer.CommitDocument(ctx); err != nil {
		return err
	}
	seal, err := writer.Finish(ctx)
	if err != nil {
		return err
	}
	check := newSaveRecordSink(j.operation, j.sequence+1, j.last, nil)
	result, err := ReadManifest(ctx, section, check)
	if err != nil {
		return err
	}
	if !result.Complete || result.Rejected != 0 || result.Uncertain != 0 || result.Committed != 1 || result.Seal != seal || seal.Bytes != length || check.binding != j.binding || check.evidence != core {
		return ErrSaveJournalCorrupt
	}
	for i, path := range paths {
		if check.pathSHA[i] != savePathSHA(path) {
			return ErrSaveJournalCorrupt
		}
	}
	j.sequence++
	j.previous = seal.SHA256
	j.offset += saveEnvelopeBytes + length
	j.last = core
	j.pathSHA = check.pathSHA
	return nil
}

// savePathSHA считает SHA-256 пути без сохранения неограниченной строки в metadata.
func savePathSHA(path string) [32]byte {
	digest := sha256.New()
	for offset := 0; offset < len(path); {
		count := min(manifestPayloadBytes, len(path)-offset)
		_, _ = digest.Write([]byte(path[offset : offset+count]))
		offset += count
	}
	var out [32]byte
	copy(out[:], digest.Sum(nil))
	return out
}
