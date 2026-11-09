package document_test

import (
	"context"
	doc "git.drblez.ru/drblez/uniedit/internal/document"
	"math/rand/v2"
	"testing"
)

func TestStoredOffsetUsesTreeWithoutFlatteningOrNativeAssumptions(t *testing.T) {
	pages, backend := testPageStore(t)
	pieces := make([]doc.Piece, 4095)
	starts := make([]uint64, len(pieces)+1)
	for index := range pieces {
		pieces[index] = piece(uint64(index+1), uint64(index%7+1))
		starts[index+1] = starts[index] + pieces[index].Length
	}
	root := rootFor(t, pages, pieces...)
	random := rand.New(rand.NewPCG(99, 12))
	before := backend.reads
	for sample := 0; sample < 1000; sample++ {
		offset := random.Uint64N(starts[len(pieces)] + 1)
		position, err := root.PositionAtStoredOffset(context.Background(), offset)
		if err != nil {
			t.Fatal(err)
		}
		index := uint64(position.PieceID) - 1
		if index >= uint64(len(pieces)) || starts[index]+position.Offset != offset || position.RootID != root.ID() {
			t.Fatal(offset, position)
		}
		if sample < 20 {
			stored, err := root.StoredOffsetOf(context.Background(), position)
			if err != nil || stored != offset {
				t.Fatal(offset, stored, err)
			}
		}
	}
	if backend.reads-before > 16000 {
		t.Fatal("поиск разворачивает дерево", backend.reads-before)
	}
	if _, err := root.PositionAtStoredOffset(context.Background(), starts[len(pieces)]+1); err == nil {
		t.Fatal("выход за root принят")
	}
	empty := rootFor(t, pages)
	if position, err := empty.PositionAtStoredOffset(context.Background(), 0); err != nil || position.PieceID != 1 || position.Offset != 0 {
		t.Fatal(position, err)
	}
}

// TestUTF8OffsetsUseKnownTreeAggregates проверяет путь к дальнему piece и
// сохранение точных byte counts после разреза UTF-8 piece без линейного обхода.
func TestUTF8OffsetsUseKnownTreeAggregates(t *testing.T) {
	ctx := context.Background()
	pages, backend := testPageStore(t)
	pieces := make([]doc.Piece, 4095)
	for index := range pieces {
		pieces[index] = piece(uint64(index+1), 8)
		pieces[index].UTF8Bytes = doc.Count{Known: true, Value: 8}
	}
	root := rootFor(t, pages, pieces...)
	span := doc.DocRange{Start: doc.DocPosition{RootID: root.ID(), PieceID: 4090, Offset: 2}, End: doc.DocPosition{RootID: root.ID(), PieceID: 4090, Offset: 3}}
	root, err := root.Splice(ctx, 2, span, doc.PieceStream{}, root.Format(), asciiBoundary)
	if err != nil {
		t.Fatal(err)
	}
	if count := root.Stats().UTF8Bytes; !count.Known || count.Value != 4095*8-1 {
		t.Fatal(count)
	}
	before := backend.reads
	position, within, err := root.PieceAtUTF8Offset(ctx, 4094*8)
	if err != nil || backend.reads-before > 64 {
		t.Fatal(position, within, backend.reads-before, err)
	}
	prefix, err := root.StoredOffsetOf(ctx, position)
	if err != nil || prefix+within != 4094*8 {
		t.Fatal(prefix, within, err)
	}
}
