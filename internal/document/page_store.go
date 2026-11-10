package document

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"
)

// PageBytes — 512 байтов одной UER1 metadata страницы, включая header и SHA-256.
const PageBytes = 512

// pageBodyEnd отделяет header/payload от последних 32 байтов SHA-256 страницы.
const pageBodyEnd = PageBytes - sha256.Size

// ErrCorruptPage — неверная схема/ссылка/hash; ErrStoreFailed — sticky отказ
// записи/Sync; ErrBoundaryUnproven — недостаточно данных для границы символа.
var (
	ErrCorruptPage      = errors.New("повреждена страница документа")
	ErrStoreFailed      = errors.New("хранилище требует обследования после ошибки записи")
	ErrBoundaryUnproven = errors.New("граница символа не подтверждена")
)

// PageBackend реализуется RPC-клиентом state worker либо его файловым адаптером.
// Контроллер не получает os.File и не выполняет дисковые вызовы в GUI-потоке.
type PageBackend interface {
	// Size под ctx возвращает текущую длину в байтах либо ошибку I/O/отмены.
	Size(ctx context.Context) (uint64, error)
	// ReadAt под ctx заполняет заимствованный dst от неотрицательного byte offset.
	// Возвращает число bytes и ошибку/EOF; dst удерживается только до возврата.
	ReadAt(ctx context.Context, dst []byte, offset int64) (int, error)
	// WriteAt под ctx пишет заимствованный src от неотрицательного byte offset.
	// Возвращает фактические bytes и ошибку; short write не считается успехом.
	WriteAt(ctx context.Context, src []byte, offset int64) (int, error)
	// Sync под ctx подтверждает прежние записи либо возвращает ошибку I/O/отмены.
	// nil не подтверждает публикацию имени файла или запись другого backend.
	Sync(ctx context.Context) error
}

// PageRef — сильная ссылка: ID страницы с 1 и Checksum SHA-256 её первых
// PageBytes-32 байтов. Нулевая ссылка допустима лишь в явно пустом поле схемы.
type PageRef struct {
	ID       uint64
	Checksum [sha256.Size]byte
}

// cachedPage связывает id с копией всех PageBytes; кэш не выдаёт mutable alias.
type cachedPage struct {
	id    uint64
	bytes [PageBytes]byte
}

// PageStoreStats описывает bounded LRU: CacheBytes — учтённые bytes с overhead,
// CachedPages — resident страницы, Pages — полные страницы файла. Failed —
// sticky запрет записи, ReadOnly — recovery/pinned режим, TailBytes — неполный
// хвост вне Pages, который нельзя молча усекать или принимать за страницу.
type PageStoreStats struct {
	CacheBytes  uint64
	CachedPages int
	Pages       uint64
	Failed      bool
	ReadOnly    bool
	TailBytes   uint64
}

// PageStore — append-only страницы. Ошибка Write/Sync закрывает дальнейшую
// запись, но не чтение прежних roots. Повтор или усечение спорного хвоста здесь
// намеренно отсутствует: его обследует восстановление после выхода владельца.
type PageStore struct {
	// mu сериализует backend/cache; backend заимствуется у файлового owner.
	mu      sync.Mutex
	backend PageBackend
	// pages — полные страницы, failed/readOnly — запреты мутации.
	pages    uint64
	failed   bool
	readOnly bool
	// tailBytes — неполный recovery хвост, capacity — число записей bounded LRU.
	tailBytes uint64
	capacity  int
	// lru задаёт вытеснение, cache отображает ID в элементы этого же списка.
	lru   *list.List
	cache map[uint64]*list.Element
}

// OpenPageStore принимает ctx, заимствованный backend и cacheBytes 1024..8 МиБ.
// Возвращает writable append-only PageStore либо ошибку параметров/Size/хвоста
// неполной страницы/слишком большого файла. Backend должен иметь одного writer,
// его физический lifecycle принадлежит caller; существующие bytes не усекутся.
func OpenPageStore(ctx context.Context, backend PageBackend, cacheBytes uint64) (*PageStore, error) {
	return openPageStore(ctx, backend, cacheBytes, false)
}

// OpenRecoveryPageStore читает только полные страницы после Wait прежнего writer.
// Оборванный хвост отражается в Stats и никогда не усечётся/не станет writable.
func OpenRecoveryPageStore(ctx context.Context, backend PageBackend, cacheBytes uint64) (*PageStore, error) {
	return openPageStore(ctx, backend, cacheBytes, true)
}

// OpenPinnedPageStore открывает readonly prefix ровно из pages полных страниц.
// ctx/cacheBytes задают отмену/кэш, backend читает append-only metadata через
// отдельного owner. pages получено при закреплении RootSnapshot до публикации.
// Возвращает store либо ошибку границ/I/O. Параллельный writer может дописывать
// хвост, но caller удерживает pin и гарантирует неизменность прежнего префикса.
func OpenPinnedPageStore(ctx context.Context, backend PageBackend, cacheBytes, pages uint64) (*PageStore, error) {
	s, err := openPageStore(ctx, backend, cacheBytes, true)
	if err != nil {
		return nil, err
	}
	if pages == 0 || pages > s.pages {
		return nil, ErrCorruptPage
	}
	s.pages, s.tailBytes = pages, 0
	return s, nil
}

// openPageStore проверяет размер и строит bounded LRU; readonly сохраняет
// неполный TailBytes для обследования, writable запрещает такой хвост.
func openPageStore(ctx context.Context, backend PageBackend, cacheBytes uint64, readOnly bool) (*PageStore, error) {
	if ctx == nil || backend == nil || cacheBytes < 1024 || cacheBytes > 8<<20 {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if !readOnly && size%PageBytes != 0 || size > math.MaxInt64 {
		return nil, ErrCorruptPage
	}
	// 256 байт запаса на list/map/служебные заголовки каждой записи.
	capacity := int(cacheBytes / (PageBytes + 256))
	return &PageStore{backend: backend, pages: size / PageBytes, readOnly: readOnly, tailBytes: size % PageBytes, capacity: capacity, lru: list.New(), cache: make(map[uint64]*list.Element)}, nil
}

// cachePage обновляет bounded LRU по ID, вытесняя старейший элемент при заполнении.
func (s *PageStore) cachePage(page cachedPage) {
	if existing := s.cache[page.id]; existing != nil {
		s.lru.MoveToFront(existing)
		return
	}
	if len(s.cache) == s.capacity {
		last := s.lru.Back()
		delete(s.cache, last.Value.(cachedPage).id)
		s.lru.Remove(last)
	}
	s.cache[page.id] = s.lru.PushFront(page)
}

// appendPage под mutex дописывает одну UER1 страницу с ID/типом/SHA-256;
// ошибка Write/short write poison-ит дальнейшую запись, не разрешая retry.
func (s *PageStore) appendPage(ctx context.Context, kind byte, payload []byte) (PageRef, error) {
	if ctx == nil || len(payload) > pageBodyEnd-16 {
		return PageRef{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return PageRef{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnly {
		return PageRef{}, ErrReadOnly
	}
	if s.failed {
		return PageRef{}, ErrStoreFailed
	}
	if s.pages >= math.MaxInt64/PageBytes {
		return PageRef{}, ErrOverflow
	}
	id := s.pages + 1
	var page [PageBytes]byte
	copy(page[:4], "UER1")
	page[4] = kind
	page[5] = 1
	binary.LittleEndian.PutUint64(page[8:16], id)
	copy(page[16:pageBodyEnd], payload)
	hash := sha256.Sum256(page[:pageBodyEnd])
	copy(page[pageBodyEnd:], hash[:])
	n, err := s.backend.WriteAt(ctx, page[:], int64(s.pages)*PageBytes)
	if err != nil || n != PageBytes {
		s.failed = true
		if err == nil {
			err = io.ErrShortWrite
		}
		return PageRef{}, err
	}
	s.pages++
	s.cachePage(cachedPage{id: id, bytes: page})
	return PageRef{ID: id, Checksum: hash}, nil
}

// readPage проверяет ID/kind/schema и оба SHA-256 из ref/страницы даже при
// cache hit; возвращаемая копия не даёт изменять resident LRU страницу.
func (s *PageStore) readPage(ctx context.Context, ref PageRef, kind byte) ([PageBytes]byte, error) {
	var page [PageBytes]byte
	if ctx == nil || ref.ID == 0 || ref.ID > math.MaxInt64/PageBytes {
		return page, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return page, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ref.ID > s.pages {
		return page, ErrCorruptPage
	}
	if existing := s.cache[ref.ID]; existing != nil {
		page = existing.Value.(cachedPage).bytes
		s.lru.MoveToFront(existing)
	} else {
		n, err := s.backend.ReadAt(ctx, page[:], int64(ref.ID-1)*PageBytes)
		if err != nil {
			return page, err
		}
		if n != PageBytes {
			return page, ErrCorruptPage
		}
	}
	hash := sha256.Sum256(page[:pageBodyEnd])
	if string(page[:4]) != "UER1" || page[4] != kind || page[5] != 1 || binary.LittleEndian.Uint64(page[8:16]) != ref.ID || hash != ref.Checksum || string(page[pageBodyEnd:]) != string(hash[:]) {
		return page, ErrCorruptPage
	}
	s.cachePage(cachedPage{id: ref.ID, bytes: page})
	return page, nil
}

// Sync подтверждает долговечность ранее записанных страниц backend под ctx.
// Возвращает ErrInvalid для nil ctx, ошибку отмены, ErrReadOnly/ErrStoreFailed
// либо ошибку backend; последняя навсегда запрещает новые записи. nil не
// публикует head в Document: caller отдельно фиксирует историю/WAL.
func (s *PageStore) Sync(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnly {
		return ErrReadOnly
	}
	if s.failed {
		return ErrStoreFailed
	}
	if err := s.backend.Sync(ctx); err != nil {
		s.failed = true
		return err
	}
	return nil
}

// Stats возвращает согласованные CacheBytes/CachedPages/Pages и признаки
// Failed/ReadOnly/TailBytes. Кэш включает 256 байтов запаса на запись; счётчики
// не читают диск и не являются измерением полного RSS процесса.
func (s *PageStore) Stats() PageStoreStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return PageStoreStats{CacheBytes: uint64(len(s.cache)) * (PageBytes + 256), CachedPages: len(s.cache), Pages: s.pages, Failed: s.failed, ReadOnly: s.readOnly, TailBytes: s.tailBytes}
}
