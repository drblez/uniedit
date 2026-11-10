package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// ErrExportAbsent означает пустой journal; повреждённые/неизвестные данные им не являются.
var ErrExportAbsent = errors.New("контрольная точка экспорта отсутствует")

// exportJournalSlot ограничивает одну metadata запись, не число строк/размер вывода.
const exportJournalSlot = 512 << 10

// ExportJournal атомарно публикует UEX1 checkpoint в двух чередующихся слотах.
// Один файловый owner использует экземпляр последовательно; после ошибки нужен
// новый OpenExportJournal и подтверждённая quiescence прежнего владельца.
type ExportJournal struct {
	// file принадлежит private export manifest; syncDirectory подтверждает его имя.
	file          document.PageBackend
	syncDirectory func(context.Context) error
	// sequence/data принадлежат последней полной записи, failed запрещает повтор Save.
	sequence uint64
	data     []byte
	failed   bool
}

// OpenExportJournal обследует file без усечения. ctx ограничивает worker I/O,
// syncDirectory закрепляет каталог после Sync файла. Возвращает journal либо
// ошибку чтения/schema/целостности; пустой файл допустим, его Load даёт ErrExportAbsent.
// File/callback заимствуются, Close остаётся обязанностью вызывающего.
func OpenExportJournal(ctx context.Context, file document.PageBackend, syncDirectory func(context.Context) error) (*ExportJournal, error) {
	if ctx == nil || file == nil || syncDirectory == nil {
		return nil, ErrInvalid
	}
	j := &ExportJournal{file: file, syncDirectory: syncDirectory}
	if _, err := j.Load(ctx); err != nil && !errors.Is(err, ErrExportAbsent) {
		return nil, err
	}
	return j, nil
}

// readExportJournalExact читает bounded часть слота; short read не маскируется EOF.
func readExportJournalExact(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	for len(data) > 0 {
		count := min(len(data), 64<<10)
		n, err := file.ReadAt(ctx, data[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n != count {
			return ErrExportRecovery
		}
		offset += uint64(n)
		data = data[n:]
	}
	return nil
}

// Load возвращает owned UEX1 bytes новейшего полного слота. ctx управляет чтением;
// оборванный новый слот сохраняет прежний, неизвестная схема запрещает перезапись.
// Ни текущий journal, ни caller data не изменяются при отказе.
func (j *ExportJournal) Load(ctx context.Context) ([]byte, error) {
	if j == nil || ctx == nil {
		return nil, ErrInvalid
	}
	size, err := j.file.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size == 0 {
		return nil, ErrExportAbsent
	}
	if size > 2*exportJournalSlot {
		return nil, ErrExportRecovery
	}
	var best []byte
	var sequence uint64
	for slot := uint64(0); slot < 2; slot++ {
		offset := slot * exportJournalSlot
		if size < offset+16 {
			continue
		}
		var header [16]byte
		if err = readExportJournalExact(ctx, j.file, header[:], offset); err != nil {
			return nil, err
		}
		if string(header[:4]) != "UEJ1" {
			if string(header[:3]) == "UEJ" {
				return nil, ErrExportSchema
			}
			continue
		}
		seq := binary.LittleEndian.Uint64(header[4:12])
		length := uint64(binary.LittleEndian.Uint32(header[12:]))
		if seq == 0 || (seq-1)%2 != slot || length < 40 || length > 256<<10 || length+48 > size-offset {
			continue
		}
		record := make([]byte, 16+length+32)
		copy(record, header[:])
		if err = readExportJournalExact(ctx, j.file, record[16:], offset+16); err != nil {
			return nil, err
		}
		digest := sha256.Sum256(record[:len(record)-32])
		if !bytes.Equal(digest[:], record[len(record)-32:]) {
			continue
		}
		data := record[16 : len(record)-32]
		if _, err = DecodeExportCheckpoint(data); errors.Is(err, ErrExportSchema) {
			return nil, err
		} else if err != nil {
			continue
		}
		if seq > sequence {
			sequence, best = seq, data
		}
	}
	if sequence == 0 {
		return nil, ErrExportRecovery
	}
	j.sequence, j.data = sequence, append(j.data[:0], best...)
	return append([]byte(nil), j.data...), nil
}

// Save публикует data после проверки UEX1, Sync файла и каталога. ctx задаёт
// deadline. Повтор тех же bytes идемпотентен. Ошибка сохраняет старый слот и
// запрещает повторную запись данным owner; caller сохраняет pin/temp для resume.
func (j *ExportJournal) Save(ctx context.Context, data []byte) error {
	if j == nil || ctx == nil {
		return ErrInvalid
	}
	if j.failed || j.sequence == math.MaxUint64 {
		return ErrExportRecovery
	}
	if _, err := DecodeExportCheckpoint(data); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if bytes.Equal(data, j.data) {
		return nil
	}
	sequence := j.sequence + 1
	record := make([]byte, 16, 16+len(data)+32)
	copy(record, "UEJ1")
	binary.LittleEndian.PutUint64(record[4:12], sequence)
	binary.LittleEndian.PutUint32(record[12:16], uint32(len(data)))
	record = append(record, data...)
	digest := sha256.Sum256(record)
	record = append(record, digest[:]...)
	offset := (sequence - 1) % 2 * exportJournalSlot
	j.failed = true
	for at := 0; at < len(record); {
		end := min(len(record), at+(64<<10))
		n, err := j.file.WriteAt(ctx, record[at:end], int64(offset+uint64(at)))
		if err != nil {
			return err
		}
		if n != end-at {
			return io.ErrShortWrite
		}
		at = end
	}
	if err := j.file.Sync(ctx); err != nil {
		return err
	}
	if err := j.syncDirectory(ctx); err != nil {
		return err
	}
	j.sequence, j.data, j.failed = sequence, append(j.data[:0], data...), false
	return nil
}
