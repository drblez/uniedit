package view

import (
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"hash/crc32"
	"io"
	"math"
	"math/bits"
	"sync"
)

// ErrVisibilityCorrupt запрещает использовать неизвестный/неполный derived файл.
var ErrVisibilityCorrupt = errors.New("повреждённая или неизвестная карта видимости")

// visibilityEntryBytes фиксирует только directory record, не объём файла.
const visibilityEntryBytes uint64 = 64

// visibilityCRC выбирает общий checksum для заголовков, записей и bitmap pages.
var visibilityCRC = crc32.MakeTable(crc32.Castagnoli)

// visibilityHeader связывает пару файлов с одной полной immutable границей.
type visibilityHeader struct {
	identity                                     VisibilityIdentity
	lines, pages, visible, dataEnd, directoryEnd uint64
	committed                                    bool
}

// VisibilityWriter последовательно строит новый derived draft. Ошибка записи
// запрещает продолжение; прежнее опубликованное поколение не затрагивается.
type VisibilityWriter struct {
	header                             visibilityHeader
	data, directory                    document.PageBackend
	written, lines, visible            uint64
	dynamic, partial, failed, finished bool
}

// visibilityCacheEntry принадлежит bounded LRU, публичные Page получают копии.
type visibilityCacheEntry struct {
	page    VisibilityPage
	element *list.Element
	cost    uint64
}

// VisibilityStore читает immutable disk pages; кэш ограничен, полного массива
// строк или directory RAM здесь нет. Backend capabilities принадлежат caller.
type VisibilityStore struct {
	mu              sync.Mutex
	header          visibilityHeader
	data, directory document.PageBackend
	cache           map[uint64]*visibilityCacheEntry
	lru             list.List
	limit, used     uint64
}

// visibilityPages считает ceiling без переполнения total+65535.
func visibilityPages(total uint64) uint64 {
	pages := total / VisibilityPageLines
	if total%VisibilityPageLines != 0 {
		pages++
	}
	return pages
}

// visibilityIdentityValid отвергает незакреплённую исходную версию.
func visibilityIdentityValid(id VisibilityIdentity) bool {
	return id.FilterID != 0 && id.Generation != 0 && id.RootID != 0 && id.Revision != 0
}

// visibilityRead требует точный bounded диапазон файла, не скрывает short read.
func visibilityRead(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	if ctx == nil || file == nil || offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
		return document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := file.ReadAt(ctx, data, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != len(data) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// visibilityWrite не повторяет спорный short write и не публикует partial bytes.
func visibilityWrite(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	if ctx == nil || file == nil || offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
		return document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := file.WriteAt(ctx, data, int64(offset))
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

// encodeVisibilityHeader записывает LE schema/identity/boundaries и CRC.
func encodeVisibilityHeader(header visibilityHeader, role byte) []byte {
	data := make([]byte, VisibilityHeaderBytes)
	copy(data, "UVS1")
	binary.LittleEndian.PutUint16(data[4:6], 1)
	data[6] = role
	if header.committed {
		data[7] = 1
	}
	values := []uint64{header.identity.FilterID, header.identity.Generation, uint64(header.identity.RootID), uint64(header.identity.Revision), header.lines, header.pages, header.visible, header.dataEnd, header.directoryEnd}
	for i, value := range values {
		binary.LittleEndian.PutUint64(data[8+i*8:], value)
	}
	binary.LittleEndian.PutUint32(data[120:], crc32.Checksum(data[:120], visibilityCRC))
	return data
}

// decodeVisibilityHeader проверяет закрытую схему до использования чисел/offsets.
func decodeVisibilityHeader(data []byte, role byte) (visibilityHeader, error) {
	if len(data) != int(VisibilityHeaderBytes) || string(data[:4]) != "UVS1" || binary.LittleEndian.Uint16(data[4:6]) != 1 || data[6] != role || data[7] != 1 || binary.LittleEndian.Uint32(data[120:]) != crc32.Checksum(data[:120], visibilityCRC) {
		return visibilityHeader{}, ErrVisibilityCorrupt
	}
	for _, b := range data[80:120] {
		if b != 0 {
			return visibilityHeader{}, ErrVisibilityCorrupt
		}
	}
	for _, b := range data[124:] {
		if b != 0 {
			return visibilityHeader{}, ErrVisibilityCorrupt
		}
	}
	get := func(at int) uint64 { return binary.LittleEndian.Uint64(data[at:]) }
	header := visibilityHeader{identity: VisibilityIdentity{FilterID: get(8), Generation: get(16), RootID: document.RootID(get(24)), Revision: document.Revision(get(32))}, lines: get(40), pages: get(48), visible: get(56), dataEnd: get(64), directoryEnd: get(72), committed: true}
	if !visibilityIdentityValid(header.identity) || header.pages != visibilityPages(header.lines) || header.visible > header.lines || header.dataEnd < VisibilityHeaderBytes || header.dataEnd > math.MaxInt64 || header.pages > (math.MaxInt64-VisibilityHeaderBytes)/visibilityEntryBytes || header.directoryEnd != VisibilityHeaderBytes+header.pages*visibilityEntryBytes {
		return visibilityHeader{}, ErrVisibilityCorrupt
	}
	return header, nil
}

// NewVisibilityWriter создаёт draft в пустых data/directory backend.
// ctx управляет I/O, identity закрепляет root/revision, total — число исходных
// строк (0 разрешён), files заимствуются. Возвращает writer/ошибку без публикации.
func NewVisibilityWriter(ctx context.Context, identity VisibilityIdentity, total uint64, data, directory document.PageBackend) (*VisibilityWriter, error) {
	return newVisibilityWriter(ctx, identity, document.Count{Known: true, Value: total}, data, directory)
}

// NewVisibilityDraft создаёт потоковый draft с ещё неизвестным числом строк.
// ctx/identity/files имеют тот же контракт; Append принимает полные страницы и
// последнюю неполную. Commit фиксирует фактически прочитанный total, не выдумывает EOF.
func NewVisibilityDraft(ctx context.Context, identity VisibilityIdentity, data, directory document.PageBackend) (*VisibilityWriter, error) {
	return newVisibilityWriter(ctx, identity, document.Count{}, data, directory)
}

// newVisibilityWriter отделяет unknown total от доказанного пустого документа.
func newVisibilityWriter(ctx context.Context, id VisibilityIdentity, total document.Count, data, directory document.PageBackend) (*VisibilityWriter, error) {
	if ctx == nil || data == nil || directory == nil || !visibilityIdentityValid(id) || total.Validate() != nil {
		return nil, document.ErrInvalid
	}
	pages := visibilityPages(total.Value)
	if pages > (math.MaxInt64-VisibilityHeaderBytes)/visibilityEntryBytes {
		return nil, document.ErrOverflow
	}
	for _, file := range []document.PageBackend{data, directory} {
		size, err := file.Size(ctx)
		if err != nil {
			return nil, err
		}
		if size != 0 {
			return nil, document.ErrInvalid
		}
	}
	w := &VisibilityWriter{header: visibilityHeader{identity: id, lines: total.Value, pages: pages, dataEnd: VisibilityHeaderBytes, directoryEnd: VisibilityHeaderBytes}, data: data, directory: directory, dynamic: !total.Known}
	if err := visibilityWrite(ctx, data, encodeVisibilityHeader(w.header, 1), 0); err != nil {
		return nil, err
	}
	if err := visibilityWrite(ctx, directory, encodeVisibilityHeader(w.header, 2), 0); err != nil {
		return nil, err
	}
	return w, nil
}

// pageVisible проверяет bitmap/padding и считает точный popcount в ≤8 КиБ.
func pageVisible(page VisibilityPage) (uint64, error) {
	if page.Count == 0 || uint64(page.Count) > VisibilityPageLines {
		return 0, ErrVisibilityCorrupt
	}
	switch page.Kind {
	case VisibilityAll:
		if len(page.Bits) != 0 {
			return 0, ErrVisibilityCorrupt
		}
		return uint64(page.Count), nil
	case VisibilityNone:
		if len(page.Bits) != 0 {
			return 0, ErrVisibilityCorrupt
		}
		return 0, nil
	case VisibilityBitmap:
		if len(page.Bits) != int((uint64(page.Count)+7)/8) {
			return 0, ErrVisibilityCorrupt
		}
		if tail := page.Count % 8; tail != 0 && page.Bits[len(page.Bits)-1]&^byte((1<<tail)-1) != 0 {
			return 0, ErrVisibilityCorrupt
		}
		var count uint64
		for _, value := range page.Bits {
			count += uint64(bits.OnesCount8(value))
		}
		return count, nil
	default:
		return 0, ErrVisibilityCorrupt
	}
}

// Append принимает следующую страницу p той же identity и точного prefix.
// ctx отменяет I/O; p заимствована до возврата. Ошибка закрывает draft для записи.
func (w *VisibilityWriter) Append(ctx context.Context, page VisibilityPage) (failure error) {
	if w == nil || w.failed || w.finished {
		return ErrVisibilityCorrupt
	}
	defer func() {
		if failure != nil {
			w.failed = true
		}
	}()
	if w.partial || page.Generation != w.header.identity.Generation || w.lines == math.MaxUint64 || page.FirstSourceLine != w.lines+1 || page.PrefixVisibleCount != w.visible {
		return ErrVisibilityCorrupt
	}
	visible, err := pageVisible(page)
	if err != nil || visible != page.VisibleCount {
		return ErrVisibilityCorrupt
	}
	if !w.dynamic && (w.written >= w.header.pages || uint64(page.Count) != min(VisibilityPageLines, w.header.lines-w.lines)) {
		return ErrVisibilityCorrupt
	}
	nextLines, err := document.Add64(w.lines, uint64(page.Count))
	if err != nil {
		return err
	}
	if w.written > (math.MaxInt64-VisibilityHeaderBytes-visibilityEntryBytes)/visibilityEntryBytes {
		return document.ErrOverflow
	}
	offset := uint64(0)
	if page.Kind == VisibilityBitmap {
		offset = w.header.dataEnd
		if err = visibilityWrite(ctx, w.data, page.Bits, offset); err != nil {
			return err
		}
	}
	record := make([]byte, visibilityEntryBytes)
	binary.LittleEndian.PutUint64(record, page.Generation)
	binary.LittleEndian.PutUint64(record[8:], page.FirstSourceLine)
	binary.LittleEndian.PutUint32(record[16:], page.Count)
	record[20] = byte(page.Kind)
	binary.LittleEndian.PutUint64(record[24:], page.VisibleCount)
	binary.LittleEndian.PutUint64(record[32:], page.PrefixVisibleCount)
	binary.LittleEndian.PutUint64(record[40:], offset)
	binary.LittleEndian.PutUint32(record[48:], uint32(len(page.Bits)))
	if len(page.Bits) > 0 {
		binary.LittleEndian.PutUint32(record[52:], crc32.Checksum(page.Bits, visibilityCRC))
	}
	binary.LittleEndian.PutUint32(record[56:], crc32.Checksum(record[:56], visibilityCRC))
	if err = visibilityWrite(ctx, w.directory, record, VisibilityHeaderBytes+w.written*visibilityEntryBytes); err != nil {
		return err
	}
	w.lines = nextLines
	w.visible += visible
	w.written++
	w.partial = uint64(page.Count) < VisibilityPageLines
	w.header.dataEnd += uint64(len(page.Bits))
	w.header.directoryEnd += visibilityEntryBytes
	return nil
}

// Commit закрепляет data перед directory/header, проверяет полный total.
// ctx задаёт срок; возвращает readonly store или ошибку, незавершённый draft не Ready.
func (w *VisibilityWriter) Commit(ctx context.Context) (store *VisibilityStore, failure error) {
	if w == nil || w.failed || w.finished {
		return nil, ErrVisibilityCorrupt
	}
	defer func() {
		if failure != nil {
			w.failed = true
		}
	}()
	if !w.dynamic && (w.lines != w.header.lines || w.written != w.header.pages) {
		return nil, ErrVisibilityCorrupt
	}
	w.header.lines, w.header.pages, w.header.visible = w.lines, w.written, w.visible
	if err := w.data.Sync(ctx); err != nil {
		return nil, err
	}
	if err := w.directory.Sync(ctx); err != nil {
		return nil, err
	}
	w.header.committed = true
	if err := visibilityWrite(ctx, w.data, encodeVisibilityHeader(w.header, 1), 0); err != nil {
		return nil, err
	}
	if err := w.data.Sync(ctx); err != nil {
		return nil, err
	}
	if err := visibilityWrite(ctx, w.directory, encodeVisibilityHeader(w.header, 2), 0); err != nil {
		return nil, err
	}
	if err := w.directory.Sync(ctx); err != nil {
		return nil, err
	}
	w.finished = true
	return OpenVisibility(ctx, w.header.identity, w.data, w.directory, VisibilityCacheLimit)
}

// OpenVisibility открывает проверенный immutable derived store.
// ctx/identity/files заимствуются, cacheBytes ≤8 МиБ (0 — без кэша).
// Возвращает store либо unknown-schema/corrupt/stale/I/O ошибку.
func OpenVisibility(ctx context.Context, id VisibilityIdentity, data, directory document.PageBackend, cacheBytes uint64) (*VisibilityStore, error) {
	if ctx == nil || data == nil || directory == nil || !visibilityIdentityValid(id) || cacheBytes > VisibilityCacheLimit {
		return nil, document.ErrInvalid
	}
	headers := make([]visibilityHeader, 2)
	for i, file := range []document.PageBackend{data, directory} {
		raw := make([]byte, VisibilityHeaderBytes)
		if err := visibilityRead(ctx, file, raw, 0); err != nil {
			return nil, err
		}
		header, err := decodeVisibilityHeader(raw, byte(i+1))
		if err != nil {
			return nil, err
		}
		headers[i] = header
		if header.identity != id {
			return nil, document.ErrStale
		}
		size, err := file.Size(ctx)
		if err != nil {
			return nil, err
		}
		expected := header.dataEnd
		if i == 1 {
			expected = header.directoryEnd
		}
		if size != expected {
			return nil, ErrVisibilityCorrupt
		}
	}
	if headers[0] != headers[1] {
		return nil, ErrVisibilityCorrupt
	}
	store := &VisibilityStore{header: headers[0], data: data, directory: directory, cache: map[uint64]*visibilityCacheEntry{}, limit: cacheBytes}
	if store.header.pages > 0 {
		if _, _, _, err := store.readEntry(ctx, store.header.pages-1); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Stats возвращает копию численных metadata/кэша без I/O и текста.
func (s *VisibilityStore) Stats() VisibilityStats {
	if s == nil {
		return VisibilityStats{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return VisibilityStats{Lines: s.header.lines, Visible: s.header.visible, Pages: s.header.pages, CacheBytes: s.used, DiskBytes: s.header.dataEnd + s.header.directoryEnd}
}

// readEntry проверяет directory metadata без загрузки bitmap (binary rank/select).
func (s *VisibilityStore) readEntry(ctx context.Context, index uint64) (VisibilityPage, uint64, uint32, error) {
	if index >= s.header.pages {
		return VisibilityPage{}, 0, 0, document.ErrInvalid
	}
	record := make([]byte, visibilityEntryBytes)
	if err := visibilityRead(ctx, s.directory, record, VisibilityHeaderBytes+index*visibilityEntryBytes); err != nil {
		return VisibilityPage{}, 0, 0, err
	}
	if record[21] != 0 || record[22] != 0 || record[23] != 0 || binary.LittleEndian.Uint32(record[60:]) != 0 || binary.LittleEndian.Uint32(record[56:]) != crc32.Checksum(record[:56], visibilityCRC) {
		return VisibilityPage{}, 0, 0, ErrVisibilityCorrupt
	}
	page := VisibilityPage{Generation: binary.LittleEndian.Uint64(record), FirstSourceLine: binary.LittleEndian.Uint64(record[8:]), Count: binary.LittleEndian.Uint32(record[16:]), Kind: VisibilityKind(record[20]), VisibleCount: binary.LittleEndian.Uint64(record[24:]), PrefixVisibleCount: binary.LittleEndian.Uint64(record[32:])}
	offset, length, checksum := binary.LittleEndian.Uint64(record[40:]), binary.LittleEndian.Uint32(record[48:]), binary.LittleEndian.Uint32(record[52:])
	first := index*VisibilityPageLines + 1
	count := min(VisibilityPageLines, s.header.lines-(first-1))
	if page.Generation != s.header.identity.Generation || page.FirstSourceLine != first || uint64(page.Count) != count || page.VisibleCount > count || page.PrefixVisibleCount > s.header.visible || page.VisibleCount > s.header.visible-page.PrefixVisibleCount || index == 0 && page.PrefixVisibleCount != 0 || index+1 == s.header.pages && page.PrefixVisibleCount+page.VisibleCount != s.header.visible {
		return VisibilityPage{}, 0, 0, ErrVisibilityCorrupt
	}
	if page.Kind == VisibilityBitmap {
		if uint64(length) != (count+7)/8 || offset < VisibilityHeaderBytes || offset > s.header.dataEnd || uint64(length) > s.header.dataEnd-offset {
			return VisibilityPage{}, 0, 0, ErrVisibilityCorrupt
		}
	} else if page.Kind == VisibilityAll || page.Kind == VisibilityNone {
		if offset != 0 || length != 0 || checksum != 0 || page.Kind == VisibilityAll && page.VisibleCount != count || page.Kind == VisibilityNone && page.VisibleCount != 0 {
			return VisibilityPage{}, 0, 0, ErrVisibilityCorrupt
		}
	} else {
		return VisibilityPage{}, 0, 0, ErrVisibilityCorrupt
	}
	return page, offset, checksum, nil
}

// loadPage возвращает immutable заимствованную страницу под mutex store.
func (s *VisibilityStore) loadPage(ctx context.Context, index uint64) (VisibilityPage, error) {
	if err := ctx.Err(); err != nil {
		return VisibilityPage{}, err
	}
	if cached := s.cache[index]; cached != nil {
		s.lru.MoveToFront(cached.element)
		return cached.page, nil
	}
	page, offset, checksum, err := s.readEntry(ctx, index)
	if err != nil {
		return VisibilityPage{}, err
	}
	if page.Kind == VisibilityBitmap {
		page.Bits = make([]byte, (uint64(page.Count)+7)/8)
		if err = visibilityRead(ctx, s.data, page.Bits, offset); err != nil {
			return VisibilityPage{}, err
		}
		if crc32.Checksum(page.Bits, visibilityCRC) != checksum {
			return VisibilityPage{}, ErrVisibilityCorrupt
		}
		count, err := pageVisible(page)
		if err != nil || count != page.VisibleCount {
			return VisibilityPage{}, ErrVisibilityCorrupt
		}
	}
	cost := uint64(len(page.Bits)) + 512
	if cost <= s.limit {
		for s.used > s.limit-cost {
			last := s.lru.Back()
			key := last.Value.(uint64)
			old := s.cache[key]
			s.used -= old.cost
			delete(s.cache, key)
			s.lru.Remove(last)
		}
		element := s.lru.PushFront(index)
		s.cache[index] = &visibilityCacheEntry{page: page, element: element, cost: cost}
		s.used += cost
	}
	return page, nil
}

// Page возвращает owned bounded копию страницы index (с 0).
// ctx управляет I/O; caller вправе менять Bits, не повреждая проверенный кэш.
func (s *VisibilityStore) Page(ctx context.Context, index uint64) (VisibilityPage, error) {
	if s == nil || ctx == nil {
		return VisibilityPage{}, document.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	page, err := s.loadPage(ctx, index)
	if err != nil {
		return VisibilityPage{}, err
	}
	page.Bits = append([]byte(nil), page.Bits...)
	return page, nil
}

// Identity возвращает immutable привязку writer к источнику и поколению.
// Результат — value copy; не публикует draft и не выполняет файлового I/O.
func (w *VisibilityWriter) Identity() VisibilityIdentity { return w.header.identity }

// Identity возвращает immutable привязку готовой маски к источнику и поколению.
// Результат — value copy; caller сверяет его до применения selection/navigation.
func (s *VisibilityStore) Identity() VisibilityIdentity { return s.header.identity }
