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

const PageBytes = 512
const pageBodyEnd = PageBytes - sha256.Size

var (
	ErrCorruptPage      = errors.New("повреждена страница документа")
	ErrStoreFailed      = errors.New("хранилище требует обследования после ошибки записи")
	ErrBoundaryUnproven = errors.New("граница символа не подтверждена")
)

// PageBackend реализуется RPC-клиентом state worker либо его файловым адаптером.
// Контроллер не получает os.File и не выполняет дисковые вызовы в GUI-потоке.
type PageBackend interface {
	Size(context.Context) (uint64, error)
	ReadAt(context.Context, []byte, int64) (int, error)
	WriteAt(context.Context, []byte, int64) (int, error)
	Sync(context.Context) error
}

type PageRef struct {
	ID       uint64
	Checksum [sha256.Size]byte
}
type cachedPage struct {
	id    uint64
	bytes [PageBytes]byte
}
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
	mu        sync.Mutex
	backend   PageBackend
	pages     uint64
	failed    bool
	readOnly  bool
	tailBytes uint64
	capacity  int
	lru       *list.List
	cache     map[uint64]*list.Element
}

func OpenPageStore(ctx context.Context, backend PageBackend, cacheBytes uint64) (*PageStore, error) {
	return openPageStore(ctx, backend, cacheBytes, false)
}

// OpenRecoveryPageStore читает только полные страницы после Wait прежнего writer.
// Оборванный хвост отражается в Stats и никогда не усечётся/не станет writable.
func OpenRecoveryPageStore(ctx context.Context, backend PageBackend, cacheBytes uint64) (*PageStore, error) {
	return openPageStore(ctx, backend, cacheBytes, true)
}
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

func (s *PageStore) Stats() PageStoreStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return PageStoreStats{CacheBytes: uint64(len(s.cache)) * (PageBytes + 256), CachedPages: len(s.cache), Pages: s.pages, Failed: s.failed, ReadOnly: s.readOnly, TailBytes: s.tailBytes}
}
