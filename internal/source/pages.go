package source

import (
	"container/list"
	"context"
	"errors"
	"io"
	"sync"
)

var ErrStaleSource = errors.New("источник изменился во время чтения")

type ReadAtBackend interface {
	ReadAt(context.Context, []byte, int64) (int, error)
}
type PageConfig struct{ PageBytes, CacheBytes uint64 }

func DefaultPageConfig() PageConfig { return PageConfig{PageBytes: 64 << 10, CacheBytes: 8 << 20} }
func (c PageConfig) Validate() error {
	if c.PageBytes == 0 || c.PageBytes > 64<<10 || c.CacheBytes > 8<<20 {
		return ErrInvalidSource
	}
	return nil
}
func (c PageConfig) PeakBytes() (uint64, error) {
	if err := c.Validate(); err != nil {
		return 0, err
	}
	return c.CacheBytes + 2*c.PageBytes + 1024, nil
}

type rawPage struct {
	number uint64
	data   []byte
}
type PageCacheStats struct {
	Entries int
	Bytes   uint64
}

// PagedReader привязан к одной наблюдаемой версии. Владелец резервирует PeakBytes
// через MemoryGovernor до создания; уменьшение CacheBytes вплоть до нуля сохраняет
// возможность чтения. Backend — изолированный файловый адаптер/RPC, без prepass.
type PagedReader struct {
	mu       sync.Mutex
	backend  ReadAtBackend
	version  SourceVersion
	config   PageConfig
	capacity int
	lru      *list.List
	cache    map[uint64]*list.Element
}

func NewPagedReader(backend ReadAtBackend, version SourceVersion, config PageConfig) (*PagedReader, error) {
	if backend == nil || version.Validate() != nil || config.Validate() != nil {
		return nil, ErrInvalidSource
	}
	return &PagedReader{backend: backend, version: version, config: config, capacity: int(config.CacheBytes / (config.PageBytes + 256)), lru: list.New(), cache: make(map[uint64]*list.Element)}, nil
}
func (r *PagedReader) Version() SourceVersion { return r.version }
func (r *PagedReader) Stats() PageCacheStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return PageCacheStats{Entries: len(r.cache), Bytes: uint64(len(r.cache)) * (r.config.PageBytes + 256)}
}

func (r *PagedReader) page(ctx context.Context, number uint64) ([]byte, error) {
	if existing := r.cache[number]; existing != nil {
		r.lru.MoveToFront(existing)
		return existing.Value.(rawPage).data, nil
	}
	// number выводится из проверенного смещения < version.Size, произведение безопасно.
	start := number * r.config.PageBytes
	size := min(r.config.PageBytes, r.version.Size-start)
	data := make([]byte, size)
	n, err := r.backend.ReadAt(ctx, data, int64(start))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, inspectError{err}
	}
	if n != len(data) {
		return nil, ErrStaleSource
	}
	if r.capacity != 0 {
		if len(r.cache) == r.capacity {
			last := r.lru.Back()
			delete(r.cache, last.Value.(rawPage).number)
			r.lru.Remove(last)
		}
		r.cache[number] = r.lru.PushFront(rawPage{number, data})
	}
	return data, nil
}

func (r *PagedReader) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if ctx == nil || offset < 0 || len(data) > 256<<10 {
		return 0, ErrInvalidSource
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(data) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if uint64(offset) >= r.version.Size {
		return 0, io.EOF
	}
	wanted := min(uint64(len(data)), r.version.Size-uint64(offset))
	copied := uint64(0)
	for copied < wanted {
		if err := ctx.Err(); err != nil {
			return int(copied), err
		}
		position := uint64(offset) + copied
		page, err := r.page(ctx, position/r.config.PageBytes)
		if err != nil {
			return int(copied), err
		}
		within := position % r.config.PageBytes
		size := min(wanted-copied, uint64(len(page))-within)
		copy(data[copied:copied+size], page[within:within+size])
		copied += size
	}
	if copied < uint64(len(data)) {
		return int(copied), io.EOF
	}
	return int(copied), nil
}
