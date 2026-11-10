package result

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"math"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// LedgerBoundary закрепляет полный дисковый каталог источников/пропусков набора.
type LedgerBoundary struct {
	// Bytes/IndexBytes — полные frames данных и фиксированного source index.
	Bytes, IndexBytes uint64
	// Sources/Skips — подтверждённые счётчики, без массива путей в RAM.
	Sources, Skips uint64
}

// SourceRecord связывает непрозрачный ID ResultRow с точным источником.
type SourceRecord struct {
	// ID монотонен с 1; Target содержит путь диска либо версию pinned буфера.
	ID     uint64
	Target search.SearchTarget
	// Format закрепляет выбранный strict codec для навигации/повтора по диску.
	Format document.Format
	// DisplayName фиксирует имя буферного документа; пустое значение использует Path/ID.
	DisplayName string `json:",omitempty"`
}

// LedgerEntry содержит либо источник, либо явный пропуск; никогда оба сразу.
type LedgerEntry struct {
	// Source и Skipped остаются immutable после durable Append.
	Source  *SourceRecord       `json:",omitempty"`
	Skipped *search.SkippedFile `json:",omitempty"`
}

// Ledger хранит paths/versions/skips отдельно от RAM списка и текстовых payload.
// Методы сериализует один scope coordinator; файлы принадлежат worker caller.
type Ledger struct {
	// data/index/identity принадлежат одному immutable поколению набора.
	data, index document.PageBackend
	identity    Identity
	// boundary продвигается после всех Sync; failed/readOnly запрещают Append.
	boundary         LedgerBoundary
	failed, readOnly bool
}

// validLedgerEntry проверяет известную схему до записи или выдачи GUI.
func validLedgerEntry(entry LedgerEntry) bool {
	if (entry.Source == nil) == (entry.Skipped == nil) {
		return false
	}
	if entry.Skipped != nil {
		return filepath.IsAbs(entry.Skipped.Path) && utf8.ValidString(entry.Skipped.Path) && !strings.ContainsRune(entry.Skipped.Path, 0) && utf8.ValidString(entry.Skipped.Reason) && entry.Skipped.Reason != ""
	}
	s := entry.Source
	v := s.Target.Version
	if s.ID == 0 || v.RootID == 0 || v.Revision == 0 || s.Format.Validate() != nil || !utf8.ValidString(s.DisplayName) || strings.ContainsRune(s.DisplayName, 0) {
		return false
	}
	if v.Source == nil {
		return v.DocumentID != 0 && s.Target.Path == ""
	}
	return v.Source.Validate() == nil && filepath.IsAbs(s.Target.Path) && utf8.ValidString(s.Target.Path) && !strings.ContainsRune(s.Target.Path, 0)
}

// CreateLedger создаёт schema 1 в двух пустых cache files data/index.
// ctx ограничивает I/O, identity принадлежит ResultStore. Возвращает ledger либо
// ошибку; частичные файлы остаются caller для обследования, не удаляются.
func CreateLedger(ctx context.Context, data, index document.PageBackend, identity Identity) (*Ledger, error) {
	if ctx == nil || data == nil || index == nil || !identity.valid() {
		return nil, ErrInvalid
	}
	for i, file := range []document.PageBackend{data, index} {
		size, err := file.Size(ctx)
		if err != nil {
			return nil, err
		}
		if size != 0 {
			return nil, ErrInvalid
		}
		header := fileHeader(identity, byte(i+4))
		if err = writeExact(ctx, file, header[:], 0); err != nil {
			return nil, err
		}
		if err = file.Sync(ctx); err != nil {
			return nil, err
		}
	}
	return &Ledger{data: data, index: index, identity: identity, boundary: LedgerBoundary{Bytes: headerBytes, IndexBytes: headerBytes}}, nil
}

// Boundary возвращает durable границу; scope manifest публикует её вместе с
// ResultStore/checkpoint, а не после каждого независимо дописанного источника.
func (l *Ledger) Boundary() LedgerBoundary { return l.boundary }

// Identity возвращает привязку каталога к одному ResultStore без файлового I/O.
// Возвращаемое значение независимо от следующих Append.
func (l *Ledger) Identity() Identity { return l.identity }

// ledgerIndex кодирует O(1) адрес source record без массива всех sources.
func ledgerIndex(id, offset, length uint64) [32]byte {
	var data [32]byte
	binary.LittleEndian.PutUint64(data[:8], id)
	binary.LittleEndian.PutUint64(data[8:16], offset)
	binary.LittleEndian.PutUint64(data[16:24], length)
	binary.LittleEndian.PutUint32(data[28:], crc32.Checksum(data[:28], resultCRC))
	return data
}

// Append закрепляет одну entry: data Write/Sync, затем source index Write/Sync.
// ctx задаёт I/O deadline. Source.ID обязан продолжать последовательность.
// Возвращает ошибку и блокирует дальнейшие записи после неопределённого I/O.
func (l *Ledger) Append(ctx context.Context, entry LedgerEntry) error {
	if l == nil || ctx == nil || !validLedgerEntry(entry) {
		return ErrInvalid
	}
	if l.readOnly {
		return document.ErrReadOnly
	}
	if l.failed {
		return ErrFailed
	}
	if entry.Source != nil && (l.boundary.Sources == math.MaxUint64 || entry.Source.ID != l.boundary.Sources+1) || entry.Skipped != nil && l.boundary.Skips == math.MaxUint64 {
		return ErrInvalid
	}
	data, err := json.Marshal(entry)
	if err != nil || len(data)+8 > MaxBatchBytes || uint64(len(data)+8) > math.MaxInt64-l.boundary.Bytes || l.boundary.IndexBytes > math.MaxInt64-32 {
		return ErrInvalid
	}
	frame := make([]byte, 8, len(data)+8)
	binary.LittleEndian.PutUint32(frame[:4], uint32(len(data)))
	binary.LittleEndian.PutUint32(frame[4:8], crc32.Checksum(data, resultCRC))
	frame = append(frame, data...)
	commit := l.boundary
	l.failed = true
	if err = writeExact(ctx, l.data, frame, commit.Bytes); err != nil {
		return err
	}
	if err = l.data.Sync(ctx); err != nil {
		return err
	}
	if entry.Source != nil {
		index := ledgerIndex(entry.Source.ID, commit.Bytes, uint64(len(frame)))
		if err = writeExact(ctx, l.index, index[:], commit.IndexBytes); err != nil {
			return err
		}
		if err = l.index.Sync(ctx); err != nil {
			return err
		}
		commit.Sources++
		commit.IndexBytes += uint64(len(index))
	} else {
		commit.Skips++
	}
	commit.Bytes += uint64(len(frame))
	l.boundary, l.failed = commit, false
	return nil
}

// readEntry проверяет frame CRC и строгую JSON схему в пределах manifest.
func (l *Ledger) readEntry(ctx context.Context, offset uint64) (LedgerEntry, uint64, error) {
	if offset < headerBytes || offset > l.boundary.Bytes || l.boundary.Bytes-offset < 8 {
		return LedgerEntry{}, offset, ErrInvalid
	}
	var header [8]byte
	if err := readExact(ctx, l.data, header[:], offset); err != nil {
		return LedgerEntry{}, offset, err
	}
	length := uint64(binary.LittleEndian.Uint32(header[:4]))
	if length == 0 || length+8 > MaxBatchBytes || length > l.boundary.Bytes-offset-8 {
		return LedgerEntry{}, offset, ErrCorrupt
	}
	data := make([]byte, int(length))
	if err := readExact(ctx, l.data, data, offset+8); err != nil {
		return LedgerEntry{}, offset, err
	}
	if crc32.Checksum(data, resultCRC) != binary.LittleEndian.Uint32(header[4:]) {
		return LedgerEntry{}, offset, ErrCorrupt
	}
	var entry LedgerEntry
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&entry) != nil || !validLedgerEntry(entry) {
		return LedgerEntry{}, offset, ErrCorrupt
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return LedgerEntry{}, offset, ErrCorrupt
	}
	return entry, offset + 8 + length, nil
}

// ReadSource читает ID через фиксированный дисковый index за O(1).
// ctx задаёт отмену; возвращает запись caller либо ошибку целостности/диапазона.
func (l *Ledger) ReadSource(ctx context.Context, id uint64) (SourceRecord, error) {
	if l == nil || ctx == nil || id == 0 || id > l.boundary.Sources {
		return SourceRecord{}, ErrInvalid
	}
	var index [32]byte
	if err := readExact(ctx, l.index, index[:], headerBytes+(id-1)*32); err != nil {
		return SourceRecord{}, err
	}
	if binary.LittleEndian.Uint64(index[:8]) != id || crc32.Checksum(index[:28], resultCRC) != binary.LittleEndian.Uint32(index[28:]) {
		return SourceRecord{}, ErrCorrupt
	}
	offset, length := binary.LittleEndian.Uint64(index[8:16]), binary.LittleEndian.Uint64(index[16:24])
	entry, next, err := l.readEntry(ctx, offset)
	if err != nil {
		return SourceRecord{}, err
	}
	if entry.Source == nil || entry.Source.ID != id || next-offset != length {
		return SourceRecord{}, ErrCorrupt
	}
	return *entry.Source, nil
}

// ReadEntries читает максимум count≤256 последовательных entries с offset.
// ctx управляет отменой, emit получает отдельную metadata запись. Возвращает
// offset следующей полной записи либо ошибку; тексты источников не читаются.
func (l *Ledger) ReadEntries(ctx context.Context, offset uint64, count uint32, emit func(LedgerEntry) error) (uint64, error) {
	if l == nil || ctx == nil || emit == nil || offset < headerBytes || offset > l.boundary.Bytes || count == 0 || count > MaxBatchRows {
		return offset, ErrInvalid
	}
	for n := uint32(0); n < count && offset < l.boundary.Bytes; n++ {
		entry, next, err := l.readEntry(ctx, offset)
		if err != nil {
			return offset, err
		}
		if err = emit(entry); err != nil {
			return offset, err
		}
		offset = next
	}
	return offset, nil
}

// OpenLedgerAt открывает readonly каталог на опубликованной manifest границе.
// ctx/files/identity задают controlled I/O. Возвращает ledger либо ошибку headers/
// размеров; frames и index проверяются при чтении, хвост не публикуется.
func OpenLedgerAt(ctx context.Context, data, index document.PageBackend, identity Identity, boundary LedgerBoundary) (*Ledger, error) {
	if ctx == nil || data == nil || index == nil || !identity.valid() || boundary.Bytes < headerBytes || boundary.Bytes > math.MaxInt64 || boundary.Sources > (math.MaxInt64-headerBytes)/32 || boundary.IndexBytes != headerBytes+boundary.Sources*32 {
		return nil, ErrInvalid
	}
	for i, file := range []document.PageBackend{data, index} {
		size, err := file.Size(ctx)
		if err != nil {
			return nil, err
		}
		limit := boundary.Bytes
		if i == 1 {
			limit = boundary.IndexBytes
		}
		if size < limit {
			return nil, ErrCorrupt
		}
		var header [headerBytes]byte
		if err = readExact(ctx, file, header[:], 0); err != nil {
			return nil, err
		}
		if header != fileHeader(identity, byte(i+4)) {
			return nil, ErrCorrupt
		}
	}
	return &Ledger{data: data, index: index, identity: identity, boundary: boundary, readOnly: true}, nil
}

// ResumeLedger проверяет все старые frames/index до authorize и усечения хвоста.
// ctx/identity/boundary закрепляют manifest, data/index поддерживают Shrink.
// authorize подтверждает Wait и отсутствие pins за boundary. Возвращает writable
// ledger либо ошибку; прежняя подтверждённая граница остаётся читаемой при отказе.
func ResumeLedger(ctx context.Context, data, index document.PageBackend, identity Identity, boundary LedgerBoundary, authorize func(context.Context) error) (*Ledger, error) {
	if authorize == nil {
		return nil, ErrInvalid
	}
	l, err := OpenLedgerAt(ctx, data, index, identity, boundary)
	if err != nil {
		return nil, err
	}
	d, ok := data.(shrinkBackend)
	if !ok {
		return nil, ErrInvalid
	}
	i, ok := index.(shrinkBackend)
	if !ok {
		return nil, ErrInvalid
	}
	sources, skips := uint64(0), uint64(0)
	for offset := uint64(headerBytes); offset < boundary.Bytes; {
		entry, next, err := l.readEntry(ctx, offset)
		if err != nil {
			return nil, err
		}
		if entry.Source != nil {
			sources++
			if entry.Source.ID != sources {
				return nil, ErrCorrupt
			}
			var actual [32]byte
			if err = readExact(ctx, index, actual[:], headerBytes+(sources-1)*32); err != nil {
				return nil, err
			}
			if actual != ledgerIndex(sources, offset, next-offset) {
				return nil, ErrCorrupt
			}
		} else {
			skips++
		}
		offset = next
	}
	if sources != boundary.Sources || skips != boundary.Skips {
		return nil, ErrCorrupt
	}
	if err = authorize(ctx); err != nil {
		return nil, err
	}
	for _, item := range []struct {
		file shrinkBackend
		size uint64
	}{{i, boundary.IndexBytes}, {d, boundary.Bytes}} {
		if err = item.file.Shrink(ctx, item.size); err != nil {
			return nil, err
		}
		if err = item.file.Sync(ctx); err != nil {
			return nil, err
		}
	}
	l.readOnly = false
	return l, nil
}
