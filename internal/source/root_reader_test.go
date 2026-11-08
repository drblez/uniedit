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
