package view

import (
	"bytes"
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"io"
	"math"
	"math/rand/v2"
	"testing"
)

// visibilityMemoryFile моделирует настоящий random access файл для property/fault
// проверок; полноразмерный source не хранится в продуктовой модели.
type visibilityMemoryFile struct {
	data             []byte
	writes, maxWrite int
	syncErr          error
}

// Size возвращает точную границу тестового файла.
func (f *visibilityMemoryFile) Size(ctx context.Context) (uint64, error) {
	return uint64(len(f.data)), ctx.Err()
}

// ReadAt имеет обычную short/EOF семантику и проверяет отмену до доступа.
func (f *visibilityMemoryFile) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 || offset >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[offset:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// WriteAt расширяет только небольшой directory/property fixture и считает peak chunk.
func (f *visibilityMemoryFile) WriteAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 {
		return 0, document.ErrInvalid
	}
	end := int(offset) + len(p)
	if end > len(f.data) {
		f.data = append(f.data, make([]byte, end-len(f.data))...)
	}
	copy(f.data[offset:], p)
	f.writes++
	f.maxWrite = max(f.maxWrite, len(p))
	return len(p), nil
}

// Sync позволяет ввести отказ публикации, не объявляя draft готовым.
func (f *visibilityMemoryFile) Sync(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.syncErr
}

// visibilityPatternFile хранит только header; полмиллиарда alternating bytes
// воспроизводятся по запросу. Проверяются реальные WriteAt и их логический объём.
type visibilityPatternFile struct {
	header           [128]byte
	size             uint64
	writes, maxWrite int
}

// Size возвращает виртуальную физическую границу без полной RAM allocation.
func (f *visibilityPatternFile) Size(ctx context.Context) (uint64, error) { return f.size, ctx.Err() }

// ReadAt воспроизводит один корректный bounded bitmap диапазон.
func (f *visibilityPatternFile) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 || uint64(offset) >= f.size {
		return 0, io.EOF
	}
	n := int(min(uint64(len(p)), f.size-uint64(offset)))
	for i := 0; i < n; i++ {
		at := uint64(offset) + uint64(i)
		if at < 128 {
			p[i] = f.header[at]
		} else {
			p[i] = 0x55
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// WriteAt принимает только header либо полный alternating payload, не сохраняет его.
func (f *visibilityPatternFile) WriteAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 {
		return 0, document.ErrInvalid
	}
	if offset < 128 {
		if uint64(offset)+uint64(len(p)) > 128 {
			return 0, document.ErrInvalid
		}
		copy(f.header[offset:], p)
	} else {
		for _, b := range p {
			if b != 0x55 {
				return 0, document.ErrInvalid
			}
		}
	}
	f.size = max(f.size, uint64(offset)+uint64(len(p)))
	f.writes++
	f.maxWrite = max(f.maxWrite, len(p))
	return len(p), nil
}

// Sync подтверждает отдельную границу виртуального backend.
func (f *visibilityPatternFile) Sync(ctx context.Context) error { return ctx.Err() }

// testVisibilityIdentity закрепляет fixture за исходной версией, не видом Qt.
func testVisibilityIdentity() VisibilityIdentity {
	return VisibilityIdentity{FilterID: 3, Generation: 7, RootID: 11, Revision: 2}
}

// visibilityFromOracle строит настоящий paged store из независимого boolean oracle.
func visibilityFromOracle(t *testing.T, oracle []bool, identities ...VisibilityIdentity) (*VisibilityStore, *visibilityMemoryFile, *visibilityMemoryFile) {
	t.Helper()
	data, directory := &visibilityMemoryFile{}, &visibilityMemoryFile{}
	id := testVisibilityIdentity()
	if len(identities) > 0 {
		id = identities[0]
	}
	writer, err := NewVisibilityWriter(t.Context(), id, uint64(len(oracle)), data, directory)
	if err != nil {
		t.Fatal("создание visibility draft", err)
	}
	prefix := uint64(0)
	for start := uint64(0); start < uint64(len(oracle)); start += VisibilityPageLines {
		count := min(VisibilityPageLines, uint64(len(oracle))-start)
		bits := make([]byte, (count+7)/8)
		visible := uint64(0)
		for i := uint64(0); i < count; i++ {
			if oracle[start+i] {
				bits[i/8] |= 1 << (i % 8)
				visible++
			}
		}
		kind := VisibilityBitmap
		if visible == 0 {
			kind = VisibilityNone
			bits = nil
		} else if visible == count {
			kind = VisibilityAll
			bits = nil
		}
		page := VisibilityPage{Generation: id.Generation, FirstSourceLine: start + 1, Count: uint32(count), Kind: kind, VisibleCount: visible, PrefixVisibleCount: prefix, Bits: bits}
		if err = writer.Append(t.Context(), page); err != nil {
			t.Fatal(err)
		}
		prefix += visible
	}
	store, err := writer.Commit(t.Context())
	if err != nil {
		t.Fatal("неполная публикация", err)
	}
	return store, data, directory
}

// TestVisibilityRankSelectProperties сравнивает All/None/Bitmap и границы страниц
// с независимым oracle; mutating Page не может отравить verified cache.
func TestVisibilityRankSelectProperties(t *testing.T) {
	random := rand.New(rand.NewPCG(81, 19))
	for _, size := range []int{0, 1, 7, 8, 9, 65535, 65536, 65537, 150000} {
		for _, kind := range []int{0, 1, 2} {
			oracle := make([]bool, size)
			for i := range oracle {
				oracle[i] = kind == 1 || kind == 2 && random.IntN(3) == 0
			}
			store, data, directory := visibilityFromOracle(t, oracle)
			reopened, err := OpenVisibility(t.Context(), testVisibilityIdentity(), data, directory, 8192+1024)
			if err != nil {
				t.Fatal(err)
			}
			total := uint64(0)
			for line, visible := range oracle {
				if visible {
					total++
				}
				rank, err := store.Rank(t.Context(), uint64(line+1))
				if err != nil || rank != total {
					t.Fatal(size, kind, line, rank, total, err)
				}
				got, err := reopened.Contains(t.Context(), uint64(line+1))
				if err != nil || got != visible {
					t.Fatal(size, line, got, visible, err)
				}
				if visible {
					selected, err := store.Select(t.Context(), total)
					if err != nil || selected != uint64(line+1) {
						t.Fatal("rank/select inverse", selected, line, err)
					}
				}
			}
			if count, err := store.Rank(t.Context(), 0); err != nil || count != 0 {
				t.Fatal(count, err)
			}
			if _, err = store.Select(t.Context(), 0); err == nil {
				t.Fatal("ordinal zero")
			}
			if _, err = store.Select(t.Context(), total+1); err == nil {
				t.Fatal("past visible EOF")
			}
			if stats := store.Stats(); stats.Lines != uint64(size) || stats.Visible != total || stats.CacheBytes > VisibilityCacheLimit {
				t.Fatal(stats)
			}
			if size > 0 {
				page, err := store.Page(t.Context(), 0)
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Bits) > 0 {
					page.Bits[0] ^= 0xff
					again, err := store.Page(t.Context(), 0)
					if err != nil || bytes.Equal(page.Bits, again.Bits) {
						t.Fatal("cache alias", err)
					}
				}
			}
		}
	}
}

// TestVisibilityFourBillionAlternatingIsDiskPaged проверяет худшую bitmap форму,
// 2 млрд visible, uint64 rank/select и ≤8 МиБ кэш без массива 4 млрд bool.
func TestVisibilityFourBillionAlternatingIsDiskPaged(t *testing.T) {
	const total uint64 = 4000000000
	data, directory := &visibilityPatternFile{}, &visibilityMemoryFile{}
	id := testVisibilityIdentity()
	writer, err := NewVisibilityWriter(t.Context(), id, total, data, directory)
	if err != nil {
		t.Fatal(err)
	}
	prefix := uint64(0)
	for start := uint64(0); start < total; start += VisibilityPageLines {
		count := min(VisibilityPageLines, total-start)
		bits := bytes.Repeat([]byte{0x55}, int((count+7)/8))
		page := VisibilityPage{Generation: id.Generation, FirstSourceLine: start + 1, Count: uint32(count), Kind: VisibilityBitmap, VisibleCount: count / 2, PrefixVisibleCount: prefix, Bits: bits}
		if err = writer.Append(t.Context(), page); err != nil {
			t.Fatal(start, err)
		}
		prefix += count / 2
	}
	store, err := writer.Commit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []uint64{1, 2, 65535, 65536, 65537, 1 << 31, 3500000001, total - 1, total} {
		rank, err := store.Rank(t.Context(), line)
		if err != nil || rank != (line+1)/2 {
			t.Fatal(line, rank, err)
		}
	}
	for _, ordinal := range []uint64{1, 32768, 1 << 30, total / 2} {
		line, err := store.Select(t.Context(), ordinal)
		if err != nil || line != ordinal*2-1 {
			t.Fatal(ordinal, line, err)
		}
	}
	// Больше 16 МиБ разных bitmap pages проходит через LRU, resident cap ≤8 МиБ.
	for index := uint64(0); index < 2100; index++ {
		line := index*29*VisibilityPageLines + 11
		got, err := store.Rank(t.Context(), line)
		if err != nil || got != (line+1)/2 {
			t.Fatal("eviction", line, got, err)
		}
	}
	stats := store.Stats()
	if stats.CacheBytes == 0 {
		t.Fatal("cache was never exercised")
	}
	if stats.Lines != total || stats.Visible != total/2 || stats.CacheBytes > VisibilityCacheLimit || stats.DiskBytes > total/8+stats.Pages*128+1024 || data.maxWrite > 8192 {
		t.Fatal(stats, data.maxWrite)
	}
}

// TestVisibilityFaultsStayUnpublished проверяет unknown-schema/CRC/stale, отмену
// до I/O, отказ Sync и границы Context у MaxUint64 без переполнения.
func TestVisibilityFaultsStayUnpublished(t *testing.T) {
	store, data, directory := visibilityFromOracle(t, []bool{true, false, true})
	id := testVisibilityIdentity()
	id.Revision++
	if _, err := OpenVisibility(t.Context(), id, data, directory, 0); err == nil {
		t.Fatal("wrong root revision")
	}
	old := directory.data[0]
	directory.data[0] ^= 0xff
	if _, err := OpenVisibility(t.Context(), testVisibilityIdentity(), data, directory, 0); err == nil {
		t.Fatal("unknown schema accepted")
	}
	directory.data[0] = old
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.Rank(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	data = &visibilityMemoryFile{}
	directory = &visibilityMemoryFile{syncErr: io.ErrShortWrite}
	writer, err := NewVisibilityWriter(t.Context(), testVisibilityIdentity(), 0, data, directory)
	if err == nil {
		if _, err = writer.Commit(t.Context()); err == nil {
			t.Fatal("failed Sync published")
		}
	}
	lo, hi, err := ContextBounds(math.MaxUint64, math.MaxUint64-1, math.MaxUint64)
	if err != nil || lo != 1 || hi != math.MaxUint64 {
		t.Fatal(lo, hi, err)
	}
	lo, hi, err = ContextBounds(10, 5, 0)
	if err != nil || lo != 5 || hi != 5 {
		t.Fatal(lo, hi, err)
	}
}

// TestContextBoundsNeverOverflow сравнивает saturating интервалы с независимыми
// крайними случаями; N не имеет продуктового ограничения 10000.
func TestContextBoundsNeverOverflow(t *testing.T) {
	for _, test := range []struct{ total, line, n, lo, hi uint64 }{
		{10, 5, 0, 5, 5}, {10, 5, 3, 2, 8}, {10, 1, 10001, 1, 10},
		{math.MaxUint64, math.MaxUint64, 1, math.MaxUint64 - 1, math.MaxUint64},
		{math.MaxUint64, math.MaxUint64 - 1, math.MaxUint64, 1, math.MaxUint64},
		{math.MaxUint64, 1, math.MaxUint64, 1, math.MaxUint64},
	} {
		lo, hi, err := ContextBounds(test.total, test.line, test.n)
		if err != nil || lo != test.lo || hi != test.hi {
			t.Fatal(test, lo, hi, err)
		}
	}
	for _, test := range [][2]uint64{{0, 0}, {1, 0}, {1, 2}} {
		if _, _, err := ContextBounds(test[0], test[1], math.MaxUint64); err == nil {
			t.Fatal("invalid source line")
		}
	}
}

// TestVisibilityBitmapCRCAndIncompleteDraftFailClosed проверяет реальную порчу
// payload/metadata, а не только неверный schema byte заголовка.
func TestVisibilityBitmapCRCAndIncompleteDraftFailClosed(t *testing.T) {
	_, data, directory := visibilityFromOracle(t, []bool{true, false, true, false, true})
	data.data[VisibilityHeaderBytes] ^= 1
	store, err := OpenVisibility(t.Context(), testVisibilityIdentity(), data, directory, 0)
	if err == nil {
		if _, err = store.Rank(t.Context(), 1); err == nil {
			t.Fatal("corrupt bitmap accepted")
		}
	}
	_, data, directory = visibilityFromOracle(t, []bool{true, false, true, false, true})
	directory.data[VisibilityHeaderBytes+24] ^= 1
	if _, err = OpenVisibility(t.Context(), testVisibilityIdentity(), data, directory, 0); err == nil {
		t.Fatal("corrupt entry accepted")
	}
	data, directory = &visibilityMemoryFile{}, &visibilityMemoryFile{}
	writer, err := NewVisibilityWriter(t.Context(), testVisibilityIdentity(), 65537, data, directory)
	if err != nil {
		t.Fatal(err)
	}
	page := VisibilityPage{Generation: 7, FirstSourceLine: 1, Count: 65536, Kind: VisibilityAll, VisibleCount: 65536}
	if err = writer.Append(t.Context(), page); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Commit(t.Context()); err == nil {
		t.Fatal("partial source declared complete")
	}
	if _, err = OpenVisibility(t.Context(), testVisibilityIdentity(), data, directory, 0); err == nil {
		t.Fatal("draft readable")
	}
	if err = writer.Append(t.Context(), page); err == nil {
		t.Fatal("failed writer reused")
	}
}

// FuzzVisibilityHeaders не допускает непроверенные directory/data headers к
// навигации; Open/Contains выполняют только bounded reads и никогда не пишут input.
func FuzzVisibilityHeaders(f *testing.F) {
	data, directory := &visibilityMemoryFile{}, &visibilityMemoryFile{}
	id := VisibilityIdentity{FilterID: 1, Generation: 1, RootID: 1, Revision: 1}
	writer, err := NewVisibilityWriter(context.Background(), id, 3, data, directory)
	if err != nil {
		f.Fatal(err)
	}
	if err = writer.Append(context.Background(), VisibilityPage{Generation: 1, FirstSourceLine: 1, Count: 3, Kind: VisibilityAll, VisibleCount: 3}); err != nil {
		f.Fatal(err)
	}
	if _, err = writer.Commit(context.Background()); err != nil {
		f.Fatal(err)
	}
	f.Add(append([]byte(nil), data.data...), append([]byte(nil), directory.data...))

	f.Add([]byte("UVS1"), []byte("UVS1"))
	f.Add([]byte{}, []byte{})
	f.Fuzz(func(t *testing.T, data, directory []byte) {
		if len(data) > 64<<10 || len(directory) > 64<<10 {
			return
		}
		a, b := &visibilityMemoryFile{data: append([]byte(nil), data...)}, &visibilityMemoryFile{data: append([]byte(nil), directory...)}
		id := VisibilityIdentity{FilterID: 1, Generation: 1, RootID: 1, Revision: 1}
		reader, err := OpenVisibility(t.Context(), id, a, b, 8<<20)
		if err == nil {
			_, _ = reader.Contains(t.Context(), 1)
		}
		if !bytes.Equal(a.data, data) || !bytes.Equal(b.data, directory) {
			t.Fatal("parser wrote inputs")
		}
	})
}
