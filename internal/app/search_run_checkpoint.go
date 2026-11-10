package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"path/filepath"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// SearchRunState связывает store, каталог источников и позицию области одним
// durable record. Текст образца/документов в ограниченный manifest не включается.
type SearchRunState struct {
	// Schema равна 1; Identity принадлежит тому же ResultStore и запросу.
	Schema   uint32
	Identity result.Identity
	// Boundary/Ledger публикуют только совместно подтверждённые префиксы файлов.
	Boundary result.Boundary
	Ledger   result.LedgerBoundary
	// Ordinal — ID текущего источника с 1; File задаёт его полную строковую границу.
	Ordinal uint64
	File    *search.Checkpoint `json:",omitempty"`
	// FileSkipped завершает текущий кандидат с явным отказом декодирования.
	// Сохранённые строки его прежнего префикса остаются доступными; resume не
	// повторяет этот кандидат, а продолжает область после него.
	FileSkipped bool `json:",omitempty"`
	// Directory указывает перед текущим кандидатом; nil для буферов/нового обхода.
	Directory *search.DirectoryCursor `json:",omitempty"`
	// Completed подтверждает EOF всей области после закрытия последнего источника.
	// При Ledger.Skips>0 обход закончен, но UI completeness остаётся Incomplete.
	Completed bool
}

// validate отклоняет несовместимые части manifest до записи/выдачи coordinator.
func (s SearchRunState) validate() error {
	if s.Schema != 1 {
		return search.ErrCheckpointSchema
	}
	if s.Identity.SetID == 0 || s.Identity.Generation == 0 || s.Identity.QuerySHA256 == [32]byte{} || s.Boundary.IndexBytes < 64 || s.Boundary.MetadataBytes < 64 || s.Boundary.PayloadBytes < 64 || s.Boundary.IndexBytes > math.MaxInt64 || s.Boundary.MetadataBytes > math.MaxInt64 || s.Boundary.PayloadBytes > math.MaxInt64 || s.Ledger.Bytes < 64 || s.Ledger.Bytes > math.MaxInt64 || s.Ledger.Sources > (math.MaxInt64-64)/32 || s.Ledger.IndexBytes != 64+s.Ledger.Sources*32 {
		return search.ErrCheckpointCorrupt
	}
	if s.FileSkipped {
		if s.File != nil || s.Ordinal == 0 || s.Ordinal != s.Ledger.Sources || s.Directory == nil {
			return search.ErrCheckpointCorrupt
		}
	} else if s.File == nil {
		if s.Ordinal != 0 || s.Ledger.Sources != 0 || s.Boundary.Rows != 0 || s.Directory != nil {
			return search.ErrCheckpointCorrupt
		}
	} else {
		if _, err := search.EncodeCheckpoint(*s.File); err != nil {
			return err
		}
		if s.Ordinal == 0 || s.Ordinal != s.Ledger.Sources || s.File.StoreGeneration != s.Identity.Generation || s.File.CommittedStoreOffset != s.Boundary.IndexBytes || s.File.ConfirmedRows != s.Boundary.Rows {
			return search.ErrCheckpointCorrupt
		}
	}
	if s.Directory != nil {
		c := s.Directory
		if !filepath.IsAbs(c.Directory) || c.PrefixSHA256 == [32]byte{} || c.Queue.Head < 64 || c.Queue.Head > c.Queue.Tail || c.Queue.Tail > math.MaxInt64 {
			return search.ErrCheckpointCorrupt
		}
	}
	return nil
}

// SearchRunJournal сохраняет два чередующихся bounded USR1 records. Один scope
// coordinator владеет journal; backend выполняет I/O в Bulk worker.
type SearchRunJournal struct {
	// backend/sequence/encoded относятся к последней полной подтверждённой записи.
	backend  document.PageBackend
	sequence uint64
	encoded  []byte
	// failed запрещает повтор Save после неопределённой записи/Sync.
	failed bool
}

// OpenSearchRunJournal обследует backend без усечения. ctx ограничивает I/O.
// Возвращает journal либо ошибку schema/целостности; пустой файл допустим,
// Load такого journal возвращает ErrSearchCheckpointAbsent.
func OpenSearchRunJournal(ctx context.Context, backend document.PageBackend) (*SearchRunJournal, error) {
	if ctx == nil || backend == nil {
		return nil, ErrInvalid
	}
	j := &SearchRunJournal{backend: backend}
	if _, err := j.Load(ctx); err != nil && !errors.Is(err, ErrSearchCheckpointAbsent) {
		return nil, err
	}
	return j, nil
}

// Load читает два слота и возвращает самый новый полный USR1 record.
// ctx задаёт отмену; оборванный новый слот не уничтожает прежний. Неизвестная
// версия схемы возвращает ошибку и запрещает перезапись даже при целом старом слоте.
func (j *SearchRunJournal) Load(ctx context.Context) (SearchRunState, error) {
	if j == nil || ctx == nil {
		return SearchRunState{}, ErrInvalid
	}
	size, err := j.backend.Size(ctx)
	if err != nil {
		return SearchRunState{}, err
	}
	if size == 0 {
		return SearchRunState{}, ErrSearchCheckpointAbsent
	}
	if size > 2*searchCheckpointSlotBytes {
		return SearchRunState{}, search.ErrCheckpointCorrupt
	}
	var best SearchRunState
	sequence := uint64(0)
	var encoded []byte
	for slot := uint64(0); slot < 2; slot++ {
		offset := slot * searchCheckpointSlotBytes
		if size < offset || size-offset < 48 {
			continue
		}
		var header [16]byte
		if err = readSearchRunExact(ctx, j.backend, header[:], offset); err != nil {
			return SearchRunState{}, err
		}
		seq, length := binary.LittleEndian.Uint64(header[4:12]), uint64(binary.LittleEndian.Uint32(header[12:]))
		if string(header[:4]) != "USR1" || seq == 0 || (seq-1)%2 != slot || length > 64<<10 || length+48 > size-offset {
			continue
		}
		record := make([]byte, int(length)+48)
		if err = readSearchRunExact(ctx, j.backend, record, offset); err != nil {
			return SearchRunState{}, err
		}
		digest := sha256.Sum256(record[:len(record)-32])
		if !bytes.Equal(header[:], record[:16]) || !bytes.Equal(digest[:], record[len(record)-32:]) {
			continue
		}
		var state SearchRunState
		decoder := json.NewDecoder(bytes.NewReader(record[16 : len(record)-32]))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&state) != nil {
			continue
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			continue
		}
		if err = state.validate(); errors.Is(err, search.ErrCheckpointSchema) {
			return SearchRunState{}, err
		} else if err != nil {
			continue
		}
		if seq > sequence {
			best, sequence, encoded = state, seq, record[16:len(record)-32]
		}
	}
	if sequence == 0 {
		return SearchRunState{}, search.ErrCheckpointCorrupt
	}
	j.sequence, j.encoded = sequence, append(j.encoded[:0], encoded...)
	return best, nil
}

// readSearchRunExact отличает реальную I/O ошибку от оборванной области record.
func readSearchRunExact(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	n, err := file.ReadAt(ctx, data, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != len(data) {
		return search.ErrCheckpointCorrupt
	}
	return nil
}

// Save записывает state в неактивный слот и Sync до продвижения sequence.
// ctx задаёт deadline; повтор тех же bytes идемпотентен. Ошибка требует нового
// owner/обследования и OpenSearchRunJournal перед последующим Save.
func (j *SearchRunJournal) Save(ctx context.Context, state SearchRunState) error {
	if j == nil || ctx == nil {
		return ErrInvalid
	}
	if err := state.validate(); err != nil {
		return err
	}
	if j.failed || j.sequence == math.MaxUint64 {
		return document.ErrStoreFailed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	body, err := json.Marshal(state)
	if err != nil || len(body) > 64<<10 {
		return search.ErrCheckpointCorrupt
	}
	if bytes.Equal(body, j.encoded) {
		return nil
	}
	sequence := j.sequence + 1
	record := make([]byte, 16, len(body)+48)
	copy(record[:4], "USR1")
	binary.LittleEndian.PutUint64(record[4:12], sequence)
	binary.LittleEndian.PutUint32(record[12:], uint32(len(body)))
	record = append(record, body...)
	digest := sha256.Sum256(record)
	record = append(record, digest[:]...)
	j.failed = true
	n, err := j.backend.WriteAt(ctx, record, int64((sequence-1)%2*searchCheckpointSlotBytes))
	if err != nil {
		return err
	}
	if n != len(record) {
		return io.ErrShortWrite
	}
	if err = j.backend.Sync(ctx); err != nil {
		return err
	}
	j.sequence, j.encoded, j.failed = sequence, append(j.encoded[:0], body...), false
	return nil
}
