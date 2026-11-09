package session

import (
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// RegistryEntry выбирает один проверенный checkpoint документа. Порядок записей
// задаётся sequence registry; время создания/mtime служебных файлов не используется.
type RegistryEntry struct {
	// DocumentID — ненулевой логический ID буфера.
	DocumentID document.DocumentID
	// Generation — namespace Root/WAL/initial SessionObject этого recovery поколения.
	Generation uint64
	// Checkpoint — ID immutable SessionObject в Generation, не native handle.
	Checkpoint uint64
	// Closed исключает вкладку из восстановления после явного закрытия.
	Closed bool
	// Discard восстанавливает сохранённый источник вместо отвергнутых dirty правок.
	Discard bool
	// Active выбирает активную вкладку среди восстановленных документов.
	Active bool
}

// Registry — append-only указатель сеанса, доступный только владельцу OS lock.
// Неудача записи запрещает дальнейший append; повреждённый файл не переписывается.
type Registry struct {
	backend  document.PageBackend // backend хранит header и последовательные 64-byte записи.
	sequence uint64               // sequence — номер последней синхронизированной записи.
	offset   uint64               // offset — конец проверенного префикса.
	failed   bool                 // failed запрещает продолжение после неизвестного результата записи.
}

// OpenRegistry читает backend под уже полученной эксклюзивной блокировкой.
// ctx ограничивает I/O; consume получает все записи по порядку и может построить
// последний выбор каждого документа. Пустой файл получает header schema 1 и Sync.
// Возвращает registry либо ошибку чтения/CRC/schema/callback; при неизвестной
// схеме или повреждении существующий backend не изменяется.
func OpenRegistry(ctx context.Context, backend document.PageBackend, consume func(RegistryEntry) error) (*Registry, error) {
	if ctx == nil || backend == nil || consume == nil {
		return nil, document.ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	r := &Registry{backend: backend, offset: 64}
	var header [64]byte
	copy(header[:4], "UERS")
	binary.LittleEndian.PutUint16(header[4:6], 1)
	binary.LittleEndian.PutUint32(header[60:], crc32.ChecksumIEEE(header[:60]))
	if size == 0 {
		n, err := backend.WriteAt(ctx, header[:], 0)
		if err != nil {
			return nil, err
		}
		if n != len(header) {
			return nil, io.ErrShortWrite
		}
		if err = backend.Sync(ctx); err != nil {
			return nil, err
		}
		return r, nil
	}
	if size < 64 || size%64 != 0 {
		return nil, ErrManifestCorrupt
	}
	var actual [64]byte
	if err = readRegistry(ctx, backend, actual[:], 0); err != nil {
		return nil, err
	}
	if string(actual[:4]) != "UERS" || binary.LittleEndian.Uint16(actual[4:6]) != 1 || binary.LittleEndian.Uint16(actual[6:8]) != 0 {
		return nil, ErrManifestSchema
	}
	if actual != header {
		return nil, ErrManifestCorrupt
	}
	for offset := uint64(64); offset < size; offset += 64 {
		if err = readRegistry(ctx, backend, actual[:], offset); err != nil {
			return nil, err
		}
		if string(actual[:4]) != "UERE" || binary.LittleEndian.Uint16(actual[4:6]) != 1 {
			return nil, ErrManifestSchema
		}
		flags := binary.LittleEndian.Uint16(actual[6:8])
		sequence := binary.LittleEndian.Uint64(actual[8:16])
		if flags&^uint16(7) != 0 || sequence != r.sequence+1 || binary.LittleEndian.Uint32(actual[60:]) != crc32.ChecksumIEEE(actual[:60]) {
			return nil, ErrManifestCorrupt
		}
		for _, b := range actual[40:60] {
			if b != 0 {
				return nil, ErrManifestSchema
			}
		}
		entry := RegistryEntry{DocumentID: document.DocumentID(binary.LittleEndian.Uint64(actual[16:24])), Generation: binary.LittleEndian.Uint64(actual[24:32]), Checkpoint: binary.LittleEndian.Uint64(actual[32:40]), Closed: flags&1 != 0, Discard: flags&2 != 0, Active: flags&4 != 0}
		if entry.DocumentID == 0 || entry.Generation == 0 || entry.Checkpoint == 0 {
			return nil, ErrManifestCorrupt
		}
		if err = consume(entry); err != nil {
			return nil, err
		}
		r.sequence = sequence
		r.offset = offset + 64
	}
	return r, nil
}

// readRegistry проверяет полное чтение одного bounded кадра.
func readRegistry(ctx context.Context, backend document.PageBackend, data []byte, offset uint64) error {
	n, err := backend.ReadAt(ctx, data, int64(offset))
	if err != nil && err != io.EOF {
		return err
	}
	if n != len(data) {
		return ErrManifestCorrupt
	}
	return nil
}

// Append публикует entry одной записью и Sync, после durable checkpoint файла.
// ctx задаёт отмену и I/O deadlines. Возвращает ошибку до/во время публикации;
// после ошибки повтор на этом Registry запрещён до отдельного обследования.
func (r *Registry) Append(ctx context.Context, entry RegistryEntry) (failure error) {
	if r == nil || ctx == nil || r.failed || entry.DocumentID == 0 || entry.Generation == 0 || entry.Checkpoint == 0 || r.sequence == math.MaxUint64 || r.offset > math.MaxInt64-64 {
		return document.ErrInvalid
	}
	var data [64]byte
	copy(data[:4], "UERE")
	binary.LittleEndian.PutUint16(data[4:6], 1)
	var flags uint16
	if entry.Closed {
		flags |= 1
	}
	if entry.Discard {
		flags |= 2
	}
	if entry.Active {
		flags |= 4
	}
	binary.LittleEndian.PutUint16(data[6:8], flags)
	for i, n := range []uint64{r.sequence + 1, uint64(entry.DocumentID), entry.Generation, entry.Checkpoint} {
		binary.LittleEndian.PutUint64(data[8+8*i:16+8*i], n)
	}
	binary.LittleEndian.PutUint32(data[60:], crc32.ChecksumIEEE(data[:60]))
	r.failed = true
	n, err := r.backend.WriteAt(ctx, data[:], int64(r.offset))
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	if err = r.backend.Sync(ctx); err != nil {
		return err
	}
	r.offset += 64
	r.sequence++
	r.failed = false
	return nil
}
