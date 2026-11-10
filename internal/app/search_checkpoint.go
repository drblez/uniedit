package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// ErrSearchCheckpointAbsent отличает новый пустой журнал от повреждённого/чужого.
var ErrSearchCheckpointAbsent = errors.New("контрольная точка поиска ещё не создана")

// searchCheckpointSlotBytes разделяет два непересекающихся bounded слота.
const searchCheckpointSlotBytes = 128 << 10

// SearchCheckpointJournal сохраняет два чередующихся USJ1 records без rename
// пользовательских файлов. SHA record защищает sequence/length/body; незавершённый
// новый слот не уничтожает прежний. Все backend вызовы выполняет I/O worker.
type SearchCheckpointJournal struct {
	// mu сериализует Load/Save/Restore единственного файлового owner.
	mu      sync.Mutex
	backend document.PageBackend
	// sequence/encoded относятся только к установленному полному record.
	sequence uint64
	encoded  []byte
	// failed запрещает слепой повтор после Write/Sync до Restore нового owner.
	failed bool
}

// OpenSearchCheckpointJournal открывает bounded backend, не создавая ложный
// checkpoint в пустом файле. ctx ограничивает чтение, backend заимствуется до
// завершения операции. Возвращает journal либо ошибку schema/целостности/I/O;
// неизвестное содержимое не усекается и не перезаписывается.
func OpenSearchCheckpointJournal(ctx context.Context, backend document.PageBackend) (*SearchCheckpointJournal, error) {
	if ctx == nil || backend == nil {
		return nil, ErrInvalid
	}
	j := &SearchCheckpointJournal{backend: backend}
	if _, err := j.load(ctx); err != nil && !errors.Is(err, ErrSearchCheckpointAbsent) {
		return nil, err
	}
	return j, nil
}

// load читает два слота под внешним mu либо до публикации нового journal.
func (j *SearchCheckpointJournal) load(ctx context.Context) (search.Checkpoint, error) {
	size, err := j.backend.Size(ctx)
	if err != nil {
		return search.Checkpoint{}, err
	}
	if size == 0 {
		return search.Checkpoint{}, ErrSearchCheckpointAbsent
	}
	if size > 2*searchCheckpointSlotBytes {
		return search.Checkpoint{}, search.ErrCheckpointCorrupt
	}
	bestSequence := uint64(0)
	var bestEncoded []byte
	var best search.Checkpoint
	for slot := uint64(0); slot < 2; slot++ {
		offset := slot * searchCheckpointSlotBytes
		if offset > size || size-offset < 16 {
			continue
		}
		var header [16]byte
		n, err := j.backend.ReadAt(ctx, header[:], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return search.Checkpoint{}, err
		}
		if n != len(header) || string(header[:4]) != "USJ1" {
			continue
		}
		sequence, length := binary.LittleEndian.Uint64(header[4:12]), binary.LittleEndian.Uint32(header[12:])
		if sequence == 0 || (sequence-1)%2 != slot || length > 64<<10 || uint64(length)+48 > size-offset {
			continue
		}
		record := make([]byte, int(length)+48)
		n, err = j.backend.ReadAt(ctx, record, int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return search.Checkpoint{}, err
		}
		if n != len(record) || !bytes.Equal(header[:], record[:16]) {
			continue
		}
		digest := sha256.Sum256(record[:len(record)-32])
		if !bytes.Equal(record[len(record)-32:], digest[:]) {
			continue
		}
		body := record[16 : len(record)-32]
		checkpoint, err := search.DecodeCheckpoint(body)
		if errors.Is(err, search.ErrCheckpointSchema) {
			return search.Checkpoint{}, err
		}
		if err != nil {
			continue
		}
		if sequence > bestSequence {
			best, bestSequence, bestEncoded = checkpoint, sequence, body
		}
	}
	if bestSequence == 0 {
		return search.Checkpoint{}, search.ErrCheckpointCorrupt
	}
	j.sequence, j.encoded = bestSequence, append(j.encoded[:0], bestEncoded...)
	return best, nil
}

// Load возвращает наиболее новый полный checkpoint или ошибку отсутствия/
// повреждения/schema/I/O. ctx задаёт отмену; повреждённый последний слот не
// уничтожает предыдущий подтверждённый record, файлы не изменяются.
func (j *SearchCheckpointJournal) Load(ctx context.Context) (search.Checkpoint, error) {
	if j == nil || ctx == nil {
		return search.Checkpoint{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.load(ctx)
}

// Save пишет проверенный c в неактивный слот и подтверждает Sync прежде, чем
// продвинуть in-memory sequence. ctx ограничивает I/O. Возвращает ошибку без
// перезаписи старого слота; повтор того же durable c идемпотентен.
func (j *SearchCheckpointJournal) Save(ctx context.Context, c search.Checkpoint) error {
	if j == nil || ctx == nil {
		return ErrInvalid
	}
	body, err := search.EncodeCheckpoint(c)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failed || j.sequence == math.MaxUint64 {
		return document.ErrStoreFailed
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if bytes.Equal(body, j.encoded) {
		return nil
	}
	sequence := j.sequence + 1
	record := make([]byte, 16, len(body)+48)
	copy(record[:4], "USJ1")
	binary.LittleEndian.PutUint64(record[4:12], sequence)
	binary.LittleEndian.PutUint32(record[12:16], uint32(len(body)))
	record = append(record, body...)
	digest := sha256.Sum256(record)
	record = append(record, digest[:]...)
	n, err := j.backend.WriteAt(ctx, record, int64(((sequence-1)%2)*searchCheckpointSlotBytes))
	if err == nil && n != len(record) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = j.backend.Sync(ctx)
	}
	if err != nil {
		j.failed = true
		return err
	}
	j.sequence, j.encoded = sequence, append(j.encoded[:0], body...)
	return nil
}

// Restore перечитывает установленный manifest и сравнивает с ожидаемым c после
// VerifyResume/Wait прежнего owner. ctx задаёт отмену; только точное совпадение
// снимает запрет нового Save. Неопределённый результат и чужой c не исправляются.
func (j *SearchCheckpointJournal) Restore(ctx context.Context, c search.Checkpoint) error {
	if j == nil || ctx == nil {
		return ErrInvalid
	}
	want, err := search.EncodeCheckpoint(c)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err = j.load(ctx); err != nil {
		return err
	}
	if !bytes.Equal(want, j.encoded) {
		return search.ErrCheckpointCorrupt
	}
	j.failed = false
	return nil
}

// Компилятор проверяет общий storage контракт writer и journal.
var _ SearchCheckpointStorage = (*SearchCheckpointJournal)(nil)
