package document

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"io"
	"math"
	"sync"
)

// StoreDescriptor связывает ненулевые ID/Generation с Bytes полного raw store,
// Kind происхождения и Encoding. Hash — SHA-256 всех raw bytes, Seal — сильная
// ссылка на Sync-нутую metadata страницу. Сам descriptor не доказывает
// неизменность внешнего backend: полный контроль выполняет Verify.
type StoreDescriptor struct {
	ID, Generation, Bytes uint64
	Kind                  PieceKind
	Encoding              Encoding
	Hash                  [sha256.Size]byte
	Seal                  PageRef
}

// StoreBuilder последовательно дописывает один raw backend и metadata pages.
// mu защищает descriptor/hash/failed/sealed; descriptor.Bytes и hash растут
// лишь после полного Append. failed запрещает retry после ошибки, sealed —
// повторную запись после Seal; физическое владение backends остаётся caller.
type StoreBuilder struct {
	mu             sync.Mutex
	pages          *PageStore
	backend        PageBackend
	descriptor     StoreDescriptor
	hash           hash.Hash
	failed, sealed bool
}

// Encoding неизменна на протяжении подготовки; Abort запрещает Seal/Append,
// но не удаляет файл, которым всё ещё может владеть state worker.
func (b *StoreBuilder) Encoding() Encoding { return b.descriptor.Encoding }

// Kind возвращает неизменный BasePiece/AddPiece текущего builder.
func (b *StoreBuilder) Kind() PieceKind { return b.descriptor.Kind }

// PageStore возвращает заимствованный metadata store builder.
// Вызывающий не получает права закрыть его физического owner или менять raw данные.
func (b *StoreBuilder) PageStore() *PageStore { return b.pages }

// WrittenBytes возвращает число байтов успешно принятых полных Append под mutex.
// Неподтверждённый short write не увеличивает счётчик и запрещает Seal.
func (b *StoreBuilder) WrittenBytes() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.descriptor.Bytes
}

// Abort необратимо запрещает Append/Seal builder, не удаляя raw файл.
// Результата не возвращает; физические ресурсы освобождает их владелец после Wait.
func (b *StoreBuilder) Abort() { b.mu.Lock(); defer b.mu.Unlock(); b.failed = true }

// NewStoreBuilder принимает ctx, metadata pages, пустой raw backend и ненулевые
// id/generation, kind BasePiece/AddPiece, поддержанную encoding. Возвращает
// новый builder либо ошибку параметров/Size; владение backends не забирает.
// Append/Seal выполняются последовательно, caller удерживает их owners до конца.
func NewStoreBuilder(ctx context.Context, pages *PageStore, backend PageBackend, id, generation uint64, kind PieceKind, encoding Encoding) (*StoreBuilder, error) {
	if ctx == nil || pages == nil || backend == nil || id == 0 || generation == 0 || (kind != BasePiece && kind != AddPiece) || encodingByte(encoding) == 0 {
		return nil, ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != 0 {
		return nil, ErrInvalid
	}
	return &StoreBuilder{pages: pages, backend: backend, descriptor: StoreDescriptor{ID: id, Generation: generation, Kind: kind, Encoding: encoding}, hash: sha256.New()}, nil
}

// Append принимает рабочую порцию, а не полный текст. Backend и его дескриптор
// принадлежат одному state worker; после Seal дальнейшей записи через API нет.
// Append заимствует data≤256 КиБ до возврата и дописывает raw backend под ctx.
// Возвращает фактически принятые байты и ошибку; только полный успех обновляет
// размер/SHA-256. Short write/ошибка навсегда блокируют builder, без слепого retry.
// Пустая порция допустима; после Seal/Abort возвращается ErrStoreFailed.
func (b *StoreBuilder) Append(ctx context.Context, data []byte) (int, error) {
	if ctx == nil || len(data) > 256<<10 {
		return 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed || b.failed {
		return 0, ErrStoreFailed
	}
	if uint64(len(data)) > math.MaxInt64-b.descriptor.Bytes {
		return 0, ErrOverflow
	}
	if len(data) == 0 {
		return 0, nil
	}
	n, err := b.backend.WriteAt(ctx, data, int64(b.descriptor.Bytes))
	if err != nil || n != len(data) {
		b.failed = true
		if err == nil {
			err = io.ErrShortWrite
		}
		return n, err
	}
	// hash.Hash.Write всегда принимает весь ввод без ошибки по контракту Go.
	_, _ = b.hash.Write(data)
	b.descriptor.Bytes += uint64(n)
	return n, nil
}

// Seal под ctx Sync-ит raw backend, пишет SHA-256 descriptor в pages и Sync-ит
// metadata. Возвращает ImmutableStore либо ошибку параметров/состояния/I/O.
// Только полный успех помечает sealed, дальнейший Append запрещён. Store
// заимствует прежний backend; физический файл не закрывается и не удаляется.
func (b *StoreBuilder) Seal(ctx context.Context) (*ImmutableStore, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed || b.failed {
		return nil, ErrStoreFailed
	}
	if err := b.backend.Sync(ctx); err != nil {
		b.failed = true
		return nil, err
	}
	copy(b.descriptor.Hash[:], b.hash.Sum(nil))
	var payload [64]byte
	binary.LittleEndian.PutUint64(payload[:8], b.descriptor.ID)
	binary.LittleEndian.PutUint64(payload[8:16], b.descriptor.Generation)
	binary.LittleEndian.PutUint64(payload[16:24], b.descriptor.Bytes)
	payload[24] = byte(b.descriptor.Kind)
	payload[25] = encodingByte(b.descriptor.Encoding)
	copy(payload[32:], b.descriptor.Hash[:])
	ref, err := b.pages.appendPage(ctx, 7, payload[:])
	if err != nil {
		b.failed = true
		return nil, err
	}
	if err = b.pages.Sync(ctx); err != nil {
		b.failed = true
		return nil, err
	}
	b.descriptor.Seal = ref
	b.sealed = true
	return &ImmutableStore{backend: b.backend, descriptor: b.descriptor}, nil
}

// ImmutableStore читает raw backend в пределах проверенного descriptor.
// Оба поля заимствуются на срок owner; API не позволяет писать после Seal,
// а подмену содержимого независимо выявляет Verify по descriptor.Hash.
type ImmutableStore struct {
	backend    PageBackend
	descriptor StoreDescriptor
}

// Descriptor возвращает копию ID/generation/размера/кодировки/hash/seal store.
// Вызов O(1), не перечитывает raw данные и не заменяет Verify.
func (s *ImmutableStore) Descriptor() StoreDescriptor { return s.descriptor }

// Piece создаёт описание диапазона start/length байтов sealed store; utf8/lines
// задают проверенные либо неизвестные декодированные counts. Возвращает Piece
// и ошибку его границ/кодировки/counts. Ненулевая ошибка запрещает публикацию
// Piece, хотя значение возвращено; I/O и проверка границы Unicode здесь отсутствуют.
func (s *ImmutableStore) Piece(start, length uint64, utf8, lines Count) (Piece, error) {
	p := Piece{StoreID: s.descriptor.ID, Generation: s.descriptor.Generation, StoreBytes: s.descriptor.Bytes, Start: start, Length: length, Encoding: s.descriptor.Encoding, Kind: s.descriptor.Kind, UTF8Bytes: utf8, LineBreaks: lines}
	return p, p.validate()
}

// LoadStoreDescriptor читает protected descriptor без открытия raw store.
// Полная проверка bytes/hash остаётся у OpenImmutableStore/Verify и I/O owner.
// LoadStoreDescriptor читает ref из pages под ctx. Возвращает descriptor
// после проверки ненулевых ID/generation, размера≤MaxInt64 и encoding/kind
// либо ошибку параметров/checksum/страницы/I/O. Raw store не открывает и не хеширует.
func LoadStoreDescriptor(ctx context.Context, pages *PageStore, ref PageRef) (StoreDescriptor, error) {
	if ctx == nil || pages == nil {
		return StoreDescriptor{}, ErrInvalid
	}
	page, err := pages.readPage(ctx, ref, 7)
	if err != nil {
		return StoreDescriptor{}, err
	}
	p := page[16:]
	d := StoreDescriptor{ID: binary.LittleEndian.Uint64(p[:8]), Generation: binary.LittleEndian.Uint64(p[8:16]), Bytes: binary.LittleEndian.Uint64(p[16:24]), Kind: PieceKind(p[24]), Encoding: byteEncoding(p[25]), Seal: ref}
	copy(d.Hash[:], p[32:64])
	if d.ID == 0 || d.Generation == 0 || d.Bytes > math.MaxInt64 || (d.Kind != BasePiece && d.Kind != AddPiece) || encodingByte(d.Encoding) == 0 {
		return StoreDescriptor{}, ErrCorruptPage
	}
	return d, nil
}

// OpenImmutableStore связывает header ref из pages с raw backend под ctx.
// Оба backends заимствуются. Возвращает ImmutableStore после проверки descriptor
// и точного размера либо ErrStale/ошибку параметров/страницы/I/O. Полный hash
// проверяет отдельный Verify; успешное открытие не утверждает проверку всех bytes.
func OpenImmutableStore(ctx context.Context, pages *PageStore, backend PageBackend, ref PageRef) (*ImmutableStore, error) {
	if ctx == nil || pages == nil || backend == nil {
		return nil, ErrInvalid
	}
	d, err := LoadStoreDescriptor(ctx, pages, ref)
	if err != nil {
		return nil, err
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != d.Bytes {
		return nil, ErrStale
	}
	return &ImmutableStore{backend: backend, descriptor: d}, nil
}

// ReadAt под ctx заполняет заимствованный data≤256 КиБ с byte offset≥0.
// Возвращает число прочитанных байтов и ошибку backend/контекста/параметров,
// io.EOF за концом или для короткой порции. Пустой data возвращает 0,nil.
// Чтение ограничено descriptor.Bytes и не меняет immutable store.
func (s *ImmutableStore) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if ctx == nil || offset < 0 || len(data) > 256<<10 {
		return 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) == 0 {
		return 0, nil
	}
	if uint64(offset) >= s.descriptor.Bytes {
		return 0, io.EOF
	}
	wanted := len(data)
	remaining := s.descriptor.Bytes - uint64(offset)
	if uint64(wanted) > remaining {
		wanted = int(remaining)
	}
	n, err := s.backend.ReadAt(ctx, data[:wanted], offset)
	if err == nil && n < len(data) {
		err = io.EOF
	}
	return n, err
}

// Verify пересчитывает весь SHA-256 raw store под ctx порциями 64 КиБ.
// Необязательный progress синхронно получает число проверенных байтов.
// Возвращает ErrCorruptPage при hash mismatch, ошибку контекста/I/O/короткого
// чтения либо nil при полном совпадении. Память O(1), данные не изменяются.
func (s *ImmutableStore) Verify(ctx context.Context, progress func(uint64)) error {
	if ctx == nil {
		return ErrInvalid
	}
	var buffer [64 << 10]byte
	h := sha256.New()
	offset := uint64(0)
	for offset < s.descriptor.Bytes {
		if err := ctx.Err(); err != nil {
			return err
		}
		size := min(uint64(len(buffer)), s.descriptor.Bytes-offset)
		n, err := s.ReadAt(ctx, buffer[:size], int64(offset))
		if err != nil {
			return err
		}
		if uint64(n) != size {
			return io.ErrUnexpectedEOF
		}
		_, _ = h.Write(buffer[:n])
		offset += uint64(n)
		if progress != nil {
			progress(offset)
		}
	}
	var actual [sha256.Size]byte
	copy(actual[:], h.Sum(nil))
	if actual != s.descriptor.Hash {
		return ErrCorruptPage
	}
	return nil
}
