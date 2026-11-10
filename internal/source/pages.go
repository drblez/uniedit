package source

import (
	"container/list"
	"context"
	"errors"
	"io"
	"sync"
)

// ErrStaleSource — источник изменился во время чтения.
var ErrStaleSource = errors.New("источник изменился во время чтения")

// ReadAtBackend даёт bounded чтение закреплённого источника через worker,
// без os.File/неограниченного mmap в контроллере.
type ReadAtBackend interface {
	// ReadAt под ctx заполняет borrowed dst от byte offset и возвращает bytes/EOF/
	// ошибку. Не удерживает dst после возврата и не изменяет исходник.
	ReadAt(ctx context.Context, dst []byte, offset int64) (int, error)
}

// PageConfig задаёт PageBytes одной raw страницы 1..64 КиБ и CacheBytes
// 0..8 МиБ. CacheBytes=0 отключает кэш, не чтение; PeakBytes допускает caller.
type PageConfig struct{ PageBytes, CacheBytes uint64 }

// DefaultPageConfig возвращает PageBytes=64 КиБ и CacheBytes=8 МиБ.
// Это рабочие лимиты чтения, не предел файла; caller допускает PeakBytes до создания.
func DefaultPageConfig() PageConfig { return PageConfig{PageBytes: 64 << 10, CacheBytes: 8 << 20} }

// Validate проверяет c: PageBytes 1..64 КиБ, CacheBytes 0..8 МиБ.
// Возвращает ErrInvalidSource либо nil; нулевой cache сохраняет возможность чтения.
func (c PageConfig) Validate() error {
	if c.PageBytes == 0 || c.PageBytes > 64<<10 || c.CacheBytes > 8<<20 {
		return ErrInvalidSource
	}
	return nil
}

// PeakBytes возвращает верхнюю оценку cache+двух страниц+1024 служебных bytes
// для checked c либо ошибку config. Измерения ОС и RAM admission выполняет caller.
func (c PageConfig) PeakBytes() (uint64, error) {
	if err := c.Validate(); err != nil {
		return 0, err
	}
	return c.CacheBytes + 2*c.PageBytes + 1024, nil
}

// rawPage связывает number исходной страницы с owned bounded data, без whole-file bytes.
type rawPage struct {
	number uint64
	data   []byte
}

// PageCacheStats содержит Entries resident страниц и Bytes учтённого cache
// с запасом на контейнеры; это не общий RSS и не длина файла.
type PageCacheStats struct {
	Entries int
	Bytes   uint64
}

// PagedReader привязан к одной наблюдаемой версии. Владелец резервирует PeakBytes
// через MemoryGovernor до создания; уменьшение CacheBytes вплоть до нуля сохраняет
// возможность чтения. Backend — изолированный файловый адаптер/RPC, без prepass.
type PagedReader struct {
	// mu защищает backend/LRU; version/config неизменны после constructor.
	mu      sync.Mutex
	backend ReadAtBackend
	version SourceVersion
	config  PageConfig
	// capacity ограничивает resident entries, lru/cache задают порядок вытеснения.
	capacity int
	lru      *list.List
	cache    map[uint64]*list.Element
}

// NewPagedReader принимает заимствованный backend, checked version и config.
// Возвращает reader этой версии либо ErrInvalidSource. Caller заранее резервирует
// config.PeakBytes; constructor не читает весь файл и не проверяет версию диска
// повторно — backend/owner обязан соблюдать frozen version при каждом чтении.
func NewPagedReader(backend ReadAtBackend, version SourceVersion, config PageConfig) (*PagedReader, error) {
	if backend == nil || version.Validate() != nil || config.Validate() != nil {
		return nil, ErrInvalidSource
	}
	return &PagedReader{backend: backend, version: version, config: config, capacity: int(config.CacheBytes / (config.PageBytes + 256)), lru: list.New(), cache: make(map[uint64]*list.Element)}, nil
}

// Version возвращает копию закреплённой SourceVersion без нового Stat/Hash.
// Изменение внешнего файла не меняет молча binding существующего reader.
func (r *PagedReader) Version() SourceVersion { return r.version }

// Stats возвращает Entries resident страниц и Bytes консервативного cache
// с overhead 256 bytes/страницу под mutex. Это не новый снимок общего RSS.
func (r *PagedReader) Stats() PageCacheStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return PageCacheStats{Entries: len(r.cache), Bytes: uint64(len(r.cache)) * (r.config.PageBytes + 256)}
}

// page под mutex читает одну исходную страницу нужного размера и обновляет
// bounded LRU. Короткая версия не заменяется нулями: возвращается ErrStaleSource.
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

// ReadAt под обязательным ctx заполняет заимствованный data с byte offset≥0
// страницами закреплённой версии. Возвращает фактические bytes и ошибку/EOF;
// короткий backend до ожидаемого конца даёт stale, не успешное усечение.
// Все операции сериализуются mutex, сам метод не запускается в GUI потоке.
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
