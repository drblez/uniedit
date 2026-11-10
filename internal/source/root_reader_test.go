package source

import (
	"context"
	"errors"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

type resolveRootPiece func(context.Context, document.Piece, func(*document.ImmutableStore) error) error

func (r resolveRootPiece) WithPiece(ctx context.Context, piece document.Piece, consume func(*document.ImmutableStore) error) error {
	return r(ctx, piece, consume)
}

func TestRootProvenanceStrictDecodedMapKeepsBaseAddAndMixedEOL(t *testing.T) {
	ctx := context.Background()
	pages, err := document.OpenPageStore(ctx, &editBackend{}, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	var pieces []document.Piece
	stores := map[uint64]*document.ImmutableStore{}
	for i, fixture := range []struct {
		encoding document.Encoding
		text     string
		kind     document.PieceKind
	}{
		{document.UTF16LE, "A🙂\r", document.BasePiece},
		{document.UTF16LE, "\nя\n", document.AddPiece},
		{document.CP866, "░\r", document.BasePiece},
	} {
		backend := &editBackend{}
		builder, err := document.NewStoreBuilder(ctx, pages, backend, uint64(i+1), 1, fixture.kind, fixture.encoding)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := NewEditPayload(builder)
		if err != nil {
			t.Fatal(err)
		}
		if err = payload.Append(ctx, 0, []byte(fixture.text)); err != nil {
			t.Fatal(err)
		}
		store, err := payload.Seal(ctx, uint64(len(fixture.text)))
		if err != nil {
			t.Fatal(err)
		}
		stores[uint64(i+1)] = store
		piece, err := store.Piece(0, store.Descriptor().Bytes, document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, piece)
	}
	index := 0
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.CRLF}, document.PieceStream{Count: 3, Next: func(context.Context) (document.Piece, error) { piece := pieces[index]; index++; return piece, nil }})
	if err != nil {
		t.Fatal(err)
	}
	provenance, err := document.NewProvenance(root)
	if err != nil {
		t.Fatal(err)
	}
	span, err := provenance.WholeRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active, maxActive, calls := 0, 0, 0
	resolver := resolveRootPiece(func(ctx context.Context, piece document.Piece, consume func(*document.ImmutableStore) error) error {
		active++
		maxActive = max(maxActive, active)
		calls++
		defer func() { active-- }()
		return consume(stores[piece.StoreID])
	})
	var text []rune
	var mapped []RootRune
	err = ReadRootRunes(ctx, provenance, span, resolver, func(value RootRune) error {
		text = append(text, value.Value)
		mapped = append(mapped, value)
		return nil
	})
	if err != nil || string(text) != "A🙂\r\nя\n░\r" || active != 0 || maxActive != 1 || (calls < 3 || calls > 5) {
		t.Fatal(string(text), err, active, maxActive, calls)
	}
	offset := uint64(0)
	for _, value := range mapped {
		if value.RangeUTF8Offset != offset || value.Range.Start.RootID != root.ID() {
			t.Fatal(value, offset)
		}
		offset += uint64(utf8.RuneLen(value.Value))
	}
	if mapped[1].Range.Start.Offset != 2 || mapped[1].Range.End.Offset != 6 || mapped[6].Range.End.Offset != 1 {
		t.Fatal("UTF-8 принят за raw UTF-16/CP866", mapped)
	}
	mappedSpan, err := MapRootUTF8Range(ctx, provenance, span, resolver, 1, 9)
	if err != nil || mappedSpan.Start.PieceID != 1 || mappedSpan.Start.Offset != 2 || mappedSpan.End.PieceID != 2 || mappedSpan.End.Offset != 4 {
		t.Fatal("карта через base/add потеряла raw UTF-16 координаты", mappedSpan, err)
	}
	// Разрез surrogate и подмена store generation не дают успешный результат.
	partial := span
	partial.Start.Offset = 4
	if err = ReadRootRunes(ctx, provenance, partial, resolver, func(RootRune) error { return nil }); !errors.Is(err, ErrInvalidEncoding) {
		t.Fatal(err)
	}
	wrong := resolveRootPiece(func(ctx context.Context, _ document.Piece, consume func(*document.ImmutableStore) error) error {
		return consume(stores[3])
	})
	if err = ReadRootRunes(ctx, provenance, span, wrong, func(RootRune) error { return nil }); !errors.Is(err, document.ErrStale) {
		t.Fatal(err)
	}
	stop := errors.New("отказ потребителя")
	if err = ReadRootRunes(ctx, provenance, span, resolver, func(RootRune) error { return stop }); !errors.Is(err, stop) || active != 0 {
		t.Fatal(err, active)
	}
}

// readRootProjection читает единицы span и собирает их проекцию, проверяя, что
// RangeUTF8Offset каждой единицы равен длине проекции перед ней.
func readRootProjection(t *testing.T, p *document.Provenance, span document.DocRange, resolver PieceResolver) ([]RootRune, []byte, error) {
	t.Helper()
	var units []RootRune
	var text []byte
	err := ReadRootRunes(context.Background(), p, span, resolver, func(value RootRune) error {
		if value.RangeUTF8Offset != uint64(len(text)) {
			t.Fatal("RangeUTF8Offset не по длине проекции", value, len(text))
		}
		units = append(units, value)
		text = value.AppendUTF8(text)
		return nil
	})
	return units, text, err
}

// checkRootBoundaries проверяет, что пустой диапазон в каждом raw offset куска 1
// принимается как граница единицы.
func checkRootBoundaries(t *testing.T, encoding document.Encoding, p *document.Provenance, root document.RootID, resolver PieceResolver, offsets []uint64) {
	t.Helper()
	for _, offset := range offsets {
		position := document.DocPosition{RootID: root, PieceID: 1, Offset: offset}
		if err := ReadRootRunes(context.Background(), p, document.DocRange{Start: position, End: position}, resolver, func(RootRune) error { return nil }); err != nil {
			t.Fatal("граница рядом с недопустимой единицей отклонена", encoding, offset, err)
		}
	}
}

// TestRootRuneReaderProjectsInvalidUnits проверяет, что недопустимые единицы
// выдаются с точными raw Range и длиной проекции, а позиции рядом с ними — границы.
func TestRootRuneReaderProjectsInvalidUnits(t *testing.T) {
	for _, test := range []struct {
		encoding   document.Encoding
		projection string
		units      []uint8
		raw        []uint64
	}{
		{document.UTF8, "\xe2\x82A\xff", []uint8{1, 1, 0, 1}, []uint64{0, 1, 2, 3, 4}},
		{document.UTF16LE, "A\xed\xa0\x80B\xed\xb0\x80", []uint8{0, 3, 0, 3}, []uint64{0, 2, 4, 6, 8}},
		{document.UTF16BE, "\xed\xa0\xbd🙂", []uint8{3, 0}, []uint64{0, 2, 6}},
		{document.CP1252, "\x81é", []uint8{1, 0}, []uint64{0, 1, 2}},
	} {
		snapshot, resolver := serializeFixture(t, test.encoding, test.projection, document.Format{})
		err := snapshot.Use(context.Background(), func(root *document.Root, _ document.DocumentSnapshot) error {
			p, err := document.NewProvenance(root)
			if err != nil {
				return err
			}
			span, err := p.WholeRange(context.Background())
			if err != nil {
				return err
			}
			units, text, err := readRootProjection(t, p, span, resolver)
			if err != nil {
				return err
			}
			if string(text) != test.projection || len(units) != len(test.units) {
				t.Fatalf("%s: %x вместо %x", test.encoding, text, test.projection)
			}
			for i, value := range units {
				if value.Invalid != test.units[i] || value.Range.Start.Offset != test.raw[i] || value.Range.End.Offset != test.raw[i+1] {
					t.Fatal(test.encoding, i, value)
				}
			}
			checkRootBoundaries(t, test.encoding, p, root.ID(), resolver, test.raw)
			return nil
		})
		if err != nil {
			t.Fatal(test.encoding, err)
		}
	}
}

func TestRootRuneReaderRejectsEmptyRangeInsideEncodedCharacter(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE} {
		snapshot, resolver := serializeFixture(t, encoding, "🙂A", document.Format{})
		err := snapshot.Use(context.Background(), func(root *document.Root, _ document.DocumentSnapshot) error {
			p, err := document.NewProvenance(root)
			if err != nil {
				return err
			}
			offset := uint64(1)
			if encoding != document.UTF8 {
				offset = 2
			}
			position := document.DocPosition{RootID: root.ID(), PieceID: 1, Offset: offset}
			return ReadRootRunes(context.Background(), p, document.DocRange{Start: position, End: position}, resolver, func(RootRune) error { t.Fatal("пустой диапазон породил данные"); return nil })
		})
		if !errors.Is(err, ErrInvalidEncoding) {
			t.Fatalf("%s: пустая позиция внутри символа принята: %v", encoding, err)
		}
	}
}
