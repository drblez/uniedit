package document_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
)

func TestProvenanceRangesMatchStoredByteOracleAndKeepOriginalRoot(t *testing.T) {
	ctx := context.Background()
	pages, _ := testPageStore(t)
	pieces := make([]doc.Piece, 127)
	starts := make([]uint64, len(pieces)+1)
	for i := range pieces {
		pieces[i] = piece(uint64(i+1), uint64(i%7+1))
		starts[i+1] = starts[i] + pieces[i].Length
	}
	root := rootFor(t, pages, pieces...)
	provenance, err := doc.NewProvenance(root)
	if err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewPCG(73, 88))
	for sample := 0; sample < 400; sample++ {
		start := random.Uint64N(starts[len(pieces)] + 1)
		end := start + random.Uint64N(starts[len(pieces)]-start+1)
		from, err := root.PositionAtStoredOffset(ctx, start)
		if err != nil {
			t.Fatal(err)
		}
		to, err := root.PositionAtStoredOffset(ctx, end)
		if err != nil {
			t.Fatal(err)
		}
		next := start
		err = provenance.WalkRange(ctx, doc.DocRange{Start: from, End: to}, func(raw doc.RawRange) error {
			index := uint64(raw.Range.Start.PieceID) - 1
			if starts[index]+raw.Range.Start.Offset != next || raw.Piece.StoreID != index+1 || raw.Piece.Start != raw.Range.Start.Offset || raw.Piece.Length == 0 || raw.Piece.Length != raw.Range.End.Offset-raw.Range.Start.Offset {
				t.Fatal("нарушен порядок/границы диапазонов", raw, next)
			}
			next += raw.Piece.Length
			return nil
		})
		if err != nil || next != end {
			t.Fatal(start, end, next, err)
		}
	}
	whole, err := provenance.WholeRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("отказ потребителя")
	if err = provenance.WalkRange(ctx, whole, func(doc.RawRange) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err = provenance.WalkRange(canceled, whole, func(doc.RawRange) error { t.Fatal("callback после отмены"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	bad := whole
	bad.End.Offset++
	if err = provenance.WalkRange(ctx, bad, func(doc.RawRange) error {
		t.Fatal("callback до проверки последней границы")
		return nil
	}); err == nil {
		t.Fatal("malformed end принят")
	}
	if provenance.RootID() != root.ID() || provenance.Format() != root.Format() {
		t.Fatal("root/provenance изменён")
	}
	empty := rootFor(t, pages)
	p, err := doc.NewProvenance(empty)
	if err != nil {
		t.Fatal(err)
	}
	span, err := p.WholeRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.WalkRange(ctx, span, func(doc.RawRange) error { t.Fatal("пустой root породил piece"); return nil }); err != nil {
		t.Fatal(err)
	}
}
