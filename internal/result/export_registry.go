package result

import (
	"context"
	"encoding/binary"
	"hash/crc32"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

const (
	// exportRetentionSlot/Pair ограничивают одну ссылку, а не число экспортов.
	exportRetentionSlot = 128
	// exportRetentionPair — 256 bytes двух чередующихся CRC/sequence слотов ссылки.
	exportRetentionPair = 256
)

// ExportRetention сохраняет одну независимую от панели ссылку на result generation.
// Plan/checkpoint/выбор адресуются ExportObject{ID,Generation:1/2/3}, query текст не хранится.
type ExportRetention struct {
	// ID≥2 монотонен; ID=1 зарезервирован для private registry.
	ID uint64
	// Store закрепляет точный immutable набор; Released разрешает последующий GC.
	Store    Identity
	Released bool
}

// ExportRegistry хранит по два CRC/sequence слота на ссылку. Всего ссылок в RAM
// нет; методы последовательно вызывает один owner под OS session lock.
type ExportRegistry struct {
	file          document.PageBackend
	syncDirectory func(context.Context) error
	// count учитывает и оборванный последний ID: этот namespace не переиспользуется.
	count  uint64
	failed bool
}

// OpenExportRegistry обследует file без усечения; пустой файл получает schema 1.
// ctx ограничивает I/O, syncDirectory закрепляет имя после Sync файла. Возвращает
// registry либо ошибку schema/header/I/O. Неизвестные/оборванные entries сохраняются
// и блокируют GC соответствующего неопределённого удержания при чтении.
func OpenExportRegistry(ctx context.Context, file document.PageBackend, syncDirectory func(context.Context) error) (*ExportRegistry, error) {
	if ctx == nil || file == nil || syncDirectory == nil {
		return nil, ErrInvalid
	}
	size, err := file.Size(ctx)
	if err != nil {
		return nil, err
	}
	var header [64]byte
	copy(header[:4], "UER1")
	binary.LittleEndian.PutUint16(header[4:6], 1)
	binary.LittleEndian.PutUint32(header[60:], crc32.Checksum(header[:60], resultCRC))
	if size == 0 {
		if err = writeExact(ctx, file, header[:], 0); err != nil {
			return nil, err
		}
		if err = file.Sync(ctx); err != nil {
			return nil, err
		}
		if err = syncDirectory(ctx); err != nil {
			return nil, err
		}
		size = 64
	} else {
		if size < 64 || size > math.MaxInt64 {
			return nil, ErrExportRecovery
		}
		var actual [64]byte
		if err = readExportJournalExact(ctx, file, actual[:], 0); err != nil {
			return nil, err
		}
		if string(actual[:4]) != "UER1" || binary.LittleEndian.Uint16(actual[4:6]) != 1 {
			return nil, ErrExportSchema
		}
		if actual != header {
			return nil, ErrExportRecovery
		}
	}
	return &ExportRegistry{file: file, syncDirectory: syncDirectory, count: (size - 64 + exportRetentionPair - 1) / exportRetentionPair}, nil
}

// encodeExportRetention кодирует один bound слота, включая reserved bytes/CRC.
func encodeExportRetention(entry ExportRetention, sequence uint64) [exportRetentionSlot]byte {
	var data [exportRetentionSlot]byte
	copy(data[:4], "UEP1")
	binary.LittleEndian.PutUint16(data[4:6], 1)
	if entry.Released {
		data[6] = 1
	}
	for index, value := range []uint64{sequence, entry.ID, entry.Store.SetID, entry.Store.Generation} {
		binary.LittleEndian.PutUint64(data[8+index*8:], value)
	}
	copy(data[40:72], entry.Store.QuerySHA256[:])
	binary.LittleEndian.PutUint32(data[124:], crc32.Checksum(data[:124], resultCRC))
	return data
}

// entry читает два bounded слота одного ID; неизвестная схема не заменяется старой.
func (r *ExportRegistry) entry(ctx context.Context, id uint64) (ExportRetention, uint64, error) {
	if r == nil || ctx == nil || id < 2 || id-2 >= r.count {
		return ExportRetention{}, 0, ErrInvalid
	}
	size, err := r.file.Size(ctx)
	if err != nil {
		return ExportRetention{}, 0, err
	}
	base := uint64(64) + (id-2)*exportRetentionPair
	var best ExportRetention
	var sequence uint64
	for slot := uint64(0); slot < 2; slot++ {
		offset := base + slot*exportRetentionSlot
		if offset > size || size-offset < exportRetentionSlot {
			continue
		}
		var data [exportRetentionSlot]byte
		if err = readExportJournalExact(ctx, r.file, data[:], offset); err != nil {
			return ExportRetention{}, 0, err
		}
		if string(data[:4]) != "UEP1" {
			if string(data[:3]) == "UEP" {
				return ExportRetention{}, 0, ErrExportSchema
			}
			continue
		}
		if binary.LittleEndian.Uint16(data[4:6]) != 1 {
			return ExportRetention{}, 0, ErrExportSchema
		}
		if data[6] > 1 || data[7] != 0 || binary.LittleEndian.Uint32(data[124:]) != crc32.Checksum(data[:124], resultCRC) {
			continue
		}
		reserved := false
		for _, value := range data[72:124] {
			reserved = reserved || value != 0
		}
		if reserved {
			continue
		}
		seq := binary.LittleEndian.Uint64(data[8:16])
		entry := ExportRetention{ID: binary.LittleEndian.Uint64(data[16:24]), Store: Identity{SetID: binary.LittleEndian.Uint64(data[24:32]), Generation: binary.LittleEndian.Uint64(data[32:40])}, Released: data[6] == 1}
		copy(entry.Store.QuerySHA256[:], data[40:72])
		if seq == 0 || (seq-1)%2 != slot || entry.ID != id || !entry.Store.valid() {
			continue
		}
		if seq > sequence {
			best, sequence = entry, seq
		}
	}
	if sequence == 0 {
		return ExportRetention{}, 0, ErrExportRecovery
	}
	return best, sequence, nil
}

// Entry возвращает одну owned ссылку id≥2 либо ошибку отсутствия/целостности/I/O.
// ctx управляет чтением; повреждённый entry не объявляется Released.
func (r *ExportRegistry) Entry(ctx context.Context, id uint64) (ExportRetention, error) {
	entry, _, err := r.entry(ctx, id)
	return entry, err
}

// save публикует inactive слот и оба durable барьера до изменения transient state.
func (r *ExportRegistry) save(ctx context.Context, entry ExportRetention, sequence uint64) error {
	if r.failed || sequence == 0 {
		return ErrExportRecovery
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data := encodeExportRetention(entry, sequence)
	offset := uint64(64) + (entry.ID-2)*exportRetentionPair + (sequence-1)%2*exportRetentionSlot
	if offset > math.MaxInt64-exportRetentionSlot {
		return ErrInvalid
	}
	r.failed = true
	if err := writeExact(ctx, r.file, data[:], offset); err != nil {
		return err
	}
	if err := r.file.Sync(ctx); err != nil {
		return err
	}
	if err := r.syncDirectory(ctx); err != nil {
		return err
	}
	r.failed = false
	return nil
}

// Reserve выделяет новый ID и удерживает store до создания temp/плана. ctx задаёт
// I/O сроки; возвращает durable ссылку либо ошибку. Даже оборванный последний ID
// после нового Open не используется повторно; файлов назначения метод не касается.
func (r *ExportRegistry) Reserve(ctx context.Context, store Identity) (ExportRetention, error) {
	if r == nil || ctx == nil || !store.valid() {
		return ExportRetention{}, ErrInvalid
	}
	if r.failed {
		return ExportRetention{}, ErrExportRecovery
	}
	if r.count > (math.MaxInt64-64-exportRetentionSlot)/exportRetentionPair {
		return ExportRetention{}, ErrInvalid
	}
	entry := ExportRetention{ID: r.count + 2, Store: store}
	if err := r.save(ctx, entry, 1); err != nil {
		return ExportRetention{}, err
	}
	r.count++
	return entry, nil
}

// Release идемпотентно снимает только id после подтверждённого успеха/явного отказа.
// ctx задаёт запись/Sync; ошибка сохраняет owner failed и требует повторного Open.
func (r *ExportRegistry) Release(ctx context.Context, id uint64) error {
	if r == nil || ctx == nil {
		return ErrInvalid
	}
	if r.failed {
		return ErrExportRecovery
	}
	entry, sequence, err := r.entry(ctx, id)
	if err != nil {
		return err
	}
	if entry.Released {
		return nil
	}
	if sequence == math.MaxUint64 {
		return ErrExportRecovery
	}
	entry.Released = true
	return r.save(ctx, entry, sequence+1)
}

// ReadPage возвращает ≤64 последовательных ссылок с ordinal first (с нуля),
// включая Released. ctx ограничивает чтение; EOF даёт короткую страницу без ошибки.
func (r *ExportRegistry) ReadPage(ctx context.Context, first uint64, count uint32) ([]ExportRetention, error) {
	if r == nil || ctx == nil || count == 0 || count > 64 {
		return nil, ErrInvalid
	}
	if first >= r.count {
		return nil, ctx.Err()
	}
	page := make([]ExportRetention, 0, min(uint64(count), r.count-first))
	for ordinal := first; ordinal < r.count && len(page) < int(count); ordinal++ {
		entry, _, err := r.entry(ctx, ordinal+2)
		if err != nil {
			return nil, err
		}
		page = append(page, entry)
	}
	return page, nil
}

// Count возвращает число зарезервированных ID без I/O, включая неопределённый хвост.
func (r *ExportRegistry) Count() uint64 {
	if r == nil {
		return 0
	}
	return r.count
}

// PinnedGeneration потоково проверяет удержание generation перед GC. ctx допускает
// отмену; повреждённая ссылка возвращает ошибку, запрещая удаление неизвестных refs.
func (r *ExportRegistry) PinnedGeneration(ctx context.Context, generation uint64) (bool, error) {
	if r == nil || ctx == nil || generation == 0 {
		return false, ErrInvalid
	}
	for ordinal := uint64(0); ordinal < r.count; ordinal++ {
		entry, _, err := r.entry(ctx, ordinal+2)
		if err != nil {
			return false, err
		}
		if !entry.Released && entry.Store.Generation == generation {
			return true, nil
		}
	}
	return false, ctx.Err()
}
