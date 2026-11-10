package search

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestFileMatchCoordinatesEveryEncoding проверяет raw/UTF-8/rune колонки на
// разных encoded ширинах, включая BOM и UTF-16 surrogate pair.
func TestFileMatchCoordinatesEveryEncoding(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		symbol := "я"
		if encoding == document.CP1252 {
			symbol = "é"
		} else if encoding == document.UTF16LE || encoding == document.UTF16BE {
			symbol = "🙂"
		}
		format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.LF}
		raw := encodedLines(t, format, symbol+"a"+symbol)
		preamble, _ := source.Preamble(format)
		r, _ := utf8.DecodeRuneInString(symbol)
		width, _ := source.EncodedRuneBytes(encoding, r)
		aWidth, _ := source.EncodedRuneBytes(encoding, 'a')
		count := 0
		err := ScanLines(t.Context(), func(emit func([]byte) error) error { return emit(raw) }, format, nil, func(line PreparedLine) error {
			mapper, err := NewLineMapper(line, FileCoordinates{RootID: 4, Format: format, Size: uint64(len(raw))}, 3)
			if err != nil {
				return err
			}
			for i, hit := range []Match{{0, uint64(len(symbol))}, {uint64(len(symbol) + 1), uint64(2*len(symbol) + 1)}} {
				mapped, err := mapper.Map(t.Context(), hit)
				start := uint64(len(preamble))
				if i == 1 {
					start += width + aWidth
				}
				if err != nil || mapped.RawStart != start || mapped.RawEnd != start+width || mapped.UTF8Start != hit.Start || mapped.UTF8End != hit.End || mapped.RuneColumn != uint64(2*i) || mapped.Range.Start.Offset != start-uint64(len(preamble)) {
					t.Fatal(encoding, i, mapped, err)
				}
				count++
			}
			return nil
		})
		if err != nil || count != 2 {
			t.Fatal(encoding, count, err)
		}
	}
}

// TestFileCoordinatesInvalidUnits переводит тройки одиночного суррогата и
// нечётного последнего байта UTF-16 в их raw-ширины, считает колонку шагами
// DecodeRune и привязывает границы regexp-совпадений внутри тройки: начало к
// началу единицы, конец к её концу.
func TestFileCoordinatesInvalidUnits(t *testing.T) {
	format := document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}
	raw := []byte{0xff, 0xfe, 'a', 0, 0, 0xd8, 'b', 0, 0x41}
	coordinates := FileCoordinates{RootID: 1, Format: format, Size: uint64(len(raw))}
	budget := &testAdmission{limit: 1 << 20}
	matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: `[^ab]`, Regexp: true, CaseSensitive: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	defer matcher.Close()
	triple := MappedMatch{RawStart: 4, RawEnd: 6, UTF8Start: 1, UTF8End: 4, RuneColumn: 1}
	tail := MappedMatch{RawStart: 8, RawEnd: 9, UTF8Start: 5, UTF8End: 8, RuneColumn: 5}
	count := 0
	err = ScanLines(t.Context(), func(emit func([]byte) error) error { return emit(raw) }, format, nil, func(line PreparedLine) error {
		text, ok := line.ResidentBytes()
		if !ok || string(text) != "a\xed\xa0\x80b\xe0\x81\x81" {
			t.Fatalf("%x", text)
		}
		check := func(mapper *LineMapper, hit Match, want MappedMatch) {
			t.Helper()
			mapped, err := mapper.Map(t.Context(), hit)
			if err != nil || mapped.RawStart != want.RawStart || mapped.RawEnd != want.RawEnd || mapped.UTF8Start != want.UTF8Start || mapped.UTF8End != want.UTF8End || mapped.RuneColumn != want.RuneColumn || mapped.Range.Start.Offset != want.RawStart-2 || mapped.Range.End.Offset != want.RawEnd-2 {
				t.Fatal(hit, mapped, err)
			}
		}
		mapper, err := NewLineMapper(line, coordinates, 1)
		if err != nil {
			return err
		}
		check(mapper, Match{1, 4}, triple)
		check(mapper, Match{5, 8}, tail)
		if mapper, err = NewLineMapper(line, coordinates, 1); err != nil {
			return err
		}
		hits := 0
		if err = matcher.ScanLine(t.Context(), text, &directCompute{}, func(hit LineMatch) error {
			want := triple
			if hits >= 3 {
				want = tail
			}
			check(mapper, hit.Match, want)
			hits++
			return nil
		}); err != nil || hits != 6 {
			t.Fatal(hits, err)
		}
		count++
		return nil
	})
	if err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

// pageMemory — PageBackend в памяти для небольшого тестового root.
type pageMemory struct{ data []byte }

func (m *pageMemory) Size(ctx context.Context) (uint64, error) { return uint64(len(m.data)), ctx.Err() }

func (m *pageMemory) ReadAt(_ context.Context, p []byte, offset int64) (int, error) {
	return bytes.NewReader(m.data).ReadAt(p, offset)
}

func (m *pageMemory) WriteAt(_ context.Context, p []byte, offset int64) (int, error) {
	if end := int(offset) + len(p); end > len(m.data) {
		m.data = append(m.data, make([]byte, end-len(m.data))...)
	}
	return copy(m.data[offset:], p), nil
}

func (m *pageMemory) Sync(ctx context.Context) error { return ctx.Err() }

// rootStores передаёт immutable store запрошенного piece тестового root.
type rootStores map[uint64]*document.ImmutableStore

func (r rootStores) WithPiece(ctx context.Context, piece document.Piece, consume func(*document.ImmutableStore) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return consume(r[piece.StoreID])
}

// TestRootCoordinatesUTF8UnitAcrossPieces переводит символ, сложившийся в
// проекции UTF-8 из байтов соседних pieces, одной единицей шириной 3: строка
// получает байты недопустимых единиц каждого piece, а конец piece не проверяется.
func TestRootCoordinatesUTF8UnitAcrossPieces(t *testing.T) {
	pages, err := document.OpenPageStore(t.Context(), &pageMemory{}, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	stores := rootStores{}
	var pieces []document.Piece
	for i, data := range []string{"x\xe2", "\x82\xacy"} {
		builder, err := document.NewStoreBuilder(t.Context(), pages, &pageMemory{}, uint64(i+1), 1, document.BasePiece, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(t.Context(), []byte(data)); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		piece, err := store.Piece(0, uint64(len(data)), document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		stores[uint64(i+1)] = store
		pieces = append(pieces, piece)
	}
	next := 0
	root, err := document.CreateRoot(t.Context(), pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{Count: uint64(len(pieces)), Next: func(context.Context) (document.Piece, error) {
		piece := pieces[next]
		next++
		return piece, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	err = ScanRootLines(t.Context(), root, stores, nil, nil, func(line PreparedLine) error {
		if text, ok := line.ResidentBytes(); !ok || string(text) != "x€y" {
			t.Fatalf("%x", text)
		}
		mapper, err := NewLineMapper(line, &RootCoordinates{Root: root}, 1)
		if err != nil {
			return err
		}
		mapped, err := mapper.Map(t.Context(), Match{1, 4})
		if err != nil || mapped.RawStart != 1 || mapped.RawEnd != 4 || mapped.RuneColumn != 1 || mapped.Range.Start.Offset != 1 || mapped.Range.End.Offset != 2 || mapped.Range.Start.PieceID == mapped.Range.End.PieceID {
			t.Fatal(mapped, err)
		}
		count++
		return nil
	})
	if err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

// TestLineMapperOverlapAndFragmentBoundary проверяет два независимых cursors и
// UTF-8 символ, разрезанный ограниченным внутренним чтением.
func TestLineMapperOverlapAndFragmentBoundary(t *testing.T) {
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	err := ScanLines(t.Context(), func(emit func([]byte) error) error { return emit([]byte("ababa")) }, format, nil, func(line PreparedLine) error {
		mapper, err := NewLineMapper(line, FileCoordinates{RootID: 1, Format: format, Size: 5}, 1)
		if err != nil {
			return err
		}
		for _, hit := range []Match{{0, 3}, {2, 5}} {
			mapped, err := mapper.Map(t.Context(), hit)
			if err != nil || mapped.RawStart != hit.Start || mapped.RawEnd != hit.End {
				t.Fatal(mapped, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("я", 32767) + "🙂" + strings.Repeat("я", 100)
	scratch := lineScratch(t)
	err = ScanLines(t.Context(), func(emit func([]byte) error) error { return emit([]byte(text)) }, format, scratch, func(line PreparedLine) error {
		mapper, err := NewLineMapper(line, FileCoordinates{RootID: 1, Format: format, Size: uint64(len(text))}, 1)
		if err != nil {
			return err
		}
		mapped, err := mapper.Map(t.Context(), Match{65534, 65538})
		if err != nil || mapped.RawStart != 65534 || mapped.RawEnd != 65538 || mapped.RuneColumn != 32767 {
			t.Fatal(mapped, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err = mapper.Map(ctx, Match{65538, 65538}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
