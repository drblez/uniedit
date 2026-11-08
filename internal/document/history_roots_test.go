package document_test

import (
	"context"
	"errors"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
)

func TestHistoryWalkRetainsAllActiveUndoAndRedoRoots(t *testing.T) {
	ctx := context.Background()
	pages, _ := testPageStore(t)
	base := rootFor(t, pages, piece(1, 1))
	history, err := doc.CreateHistory(ctx, pages, 1, base.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	roots := []doc.PageRef{base.Reference()}
	current := base
	for i := uint64(2); i <= 6; i++ {
		at := position(current, current.Stats().Pieces, 1)
		next, err := current.Splice(ctx, doc.Revision(i), doc.DocRange{Start: at, End: at}, stream(piece(i, 1)), current.Format(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = history.Commit(ctx, doc.Revision(i-1), current.Reference(), next.Reference(), i); err != nil {
			t.Fatal(err)
		}
		current = next
		roots = append(roots, current.Reference())
	}
	if err = history.Undo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	if err = history.Undo(ctx, 7); err != nil {
		t.Fatal(err)
	}
	before, head := history.Snapshot(), history.Reference()
	found := map[doc.PageRef]bool{}
	if err = history.WalkRoots(ctx, func(ref doc.PageRef) error { found[ref] = true; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		if !found[root] {
			t.Fatal("active undo/redo root потерян", root)
		}
	}
	if len(found) != len(roots) || history.Reference() != head || history.Snapshot() != before {
		t.Fatal("обход изменил history", len(found))
	}
	stop := errors.New("отказ потребителя")
	if err = history.WalkRoots(ctx, func(doc.PageRef) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err = history.WalkRoots(canceled, func(doc.PageRef) error { t.Fatal("callback после Cancel"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
