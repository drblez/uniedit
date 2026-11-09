//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// TestRootProjectionCrossesStoresAndResumesWithoutLosingBytes проверяет общий
// root, CRLF между pieces, ограниченный бюджет и продолжение с последней границы.
func TestRootProjectionCrossesStoresAndResumesWithoutLosingBytes(t *testing.T) {
	ctx := context.Background()
	pages, err := document.OpenPageStore(ctx, newEditorPages(t), 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	stores := actionStores{}
	texts := [][]byte{[]byte("начало\r"), []byte("\n🙂"), bytes.Repeat([]byte("я"), 100000), []byte("\nконец")}
	pieces := make([]document.Piece, len(texts))
	var want bytes.Buffer
	for index, text := range texts {
		id := uint64(index + 1)
		builder, err := document.NewStoreBuilder(ctx, pages, newEditorPages(t), id, 1, document.BasePiece, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(ctx, text); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stores[id] = store
		pieces[index], err = store.Piece(0, uint64(len(text)), document.Count{Known: true, Value: uint64(len(text))}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		want.Write(text)
	}
	index := 0
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{Count: uint64(len(pieces)), Next: func(context.Context) (document.Piece, error) { piece := pieces[index]; index++; return piece, nil }})
	if err != nil {
		t.Fatal(err)
	}
	start, err := root.PositionAtStoredOffset(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	line := view.LineReference{Number: document.Count{Known: true, Value: 1}, Start: start}
	var actual bytes.Buffer
	for generation := uint64(1); ; generation++ {
		page, err := view.ReadRootProjection(ctx, root, stores, view.ViewportRequest{DocumentID: 1, RootID: root.ID(), Revision: 1, WindowGeneration: generation, Start: start, PageBytes: 16 << 10, FragmentBytes: 1024}, line)
		if err != nil {
			t.Fatal(err)
		}
		if page.Bytes > 16<<10 {
			t.Fatal("page budget", page.Bytes)
		}
		for fragmentIndex, fragment := range page.Fragments {
			if len(fragment.Text) > 1024 {
				t.Fatal("fragment budget")
			}
			actual.Write(fragment.Text)
			segment := page.WindowMap.Segments[fragmentIndex]
			mapped, err := page.Range(segment.LocalStart, segment.LocalEnd, 1, generation)
			if err != nil {
				t.Fatal(err)
			}
			for _, pair := range [][2]document.DocPosition{{mapped.Start, fragment.Range.Start}, {mapped.End, fragment.Range.End}} {
				a, err := root.StoredOffsetOf(ctx, pair[0])
				if err != nil {
					t.Fatal(err)
				}
				b, err := root.StoredOffsetOf(ctx, pair[1])
				if err != nil || a != b {
					t.Fatal("WindowMap mismatch", a, b, err)
				}
			}
		}
		if !page.More {
			break
		}
		if len(page.Fragments) == 0 {
			t.Fatal("page made no progress")
		}
		last := page.Fragments[len(page.Fragments)-1]
		if start == last.Range.End {
			t.Fatal("resume did not advance")
		}
		start = last.Range.End
		line = last.OriginalLine
		if !last.ContinuesAfter {
			line.Number, err = line.Number.Add(document.Count{Known: true, Value: 1})
			line.Start = start
			if err != nil {
				t.Fatal(err)
			}
		}
		if generation > 1000 {
			t.Fatal("resume loop")
		}
	}
	if !bytes.Equal(actual.Bytes(), want.Bytes()) {
		t.Fatal("projection lost/duplicated bytes", actual.Len(), want.Len())
	}
}
