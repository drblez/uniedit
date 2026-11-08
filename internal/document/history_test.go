package document_test

import (
	"context"
	"errors"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
)

func TestAtomicDocumentHistoryCommitCancelAndUndo(t *testing.T) {
	ctx := context.Background()
	s, _ := testPageStore(t)
	base := rootFor(t, s, piece(1, 3))
	history, err := doc.CreateHistory(ctx, s, 1, base.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	document, err := doc.NewDocument(doc.DocumentOptions{ID: 1, RootID: base.ID(), HistoryID: 1, Mode: doc.EditFull, Format: base.Format(), Recovery: doc.Protected})
	if err != nil {
		t.Fatal(err)
	}
	p := position(base, 1, 3)
	span := doc.DocRange{Start: p, End: p}
	tx, err := doc.PrepareTransaction(ctx, document, base, span, stream(piece(2, 2)), base.Format(), nil)
	if err != nil {
		t.Fatal(err)
	}
	before := document.Snapshot()
	historyBefore := history.Snapshot()
	tx.Abort()
	if err = tx.Commit(ctx, document, history, 1); err == nil || document.Snapshot() != before || history.Snapshot() != historyBefore {
		t.Fatal("abort изменил авторитет", err)
	}
	tx, err = doc.PrepareTransaction(ctx, document, base, span, stream(piece(2, 2)), base.Format(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx, document, history, 2); err != nil {
		t.Fatal(err)
	}
	if state := document.Snapshot(); state.RootID != tx.Root().ID() || !state.Dirty || state.Revision != 2 || history.Snapshot().Root != tx.Root().Reference() {
		t.Fatal("Document/history разошлись", state, history.Snapshot())
	}
	if err = tx.Commit(ctx, document, history, 2); err == nil {
		t.Fatal("повторный Commit принят")
	}
	if err = doc.UndoDocument(ctx, document, history, 2); err != nil {
		t.Fatal(err)
	}
	if state := document.Snapshot(); state.RootID != base.ID() || state.Dirty || state.Revision != 3 {
		t.Fatal("undo потерял savepoint", state)
	}
	if err = doc.RedoDocument(ctx, document, history, 3); err != nil {
		t.Fatal(err)
	}
	if state := document.Snapshot(); state.RootID != tx.Root().ID() || !state.Dirty || state.Revision != 4 {
		t.Fatal(state)
	}
}

func TestHistoryCoalescesGroupAndRetainsAbandonedRedo(t *testing.T) {
	ctx := context.Background()
	s, _ := testPageStore(t)
	base := rootFor(t, s, piece(1, 1))
	history, err := doc.CreateHistory(ctx, s, 1, base.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	one := rootFor(t, s, piece(2, 1))
	two := rootFor(t, s, piece(3, 1))
	if err = history.Commit(ctx, 1, base.Reference(), one.Reference(), 10); err != nil {
		t.Fatal(err)
	}
	if err = history.Commit(ctx, 2, one.Reference(), two.Reference(), 10); err != nil {
		t.Fatal(err)
	}
	if err = history.Undo(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if history.Snapshot().Root != base.Reference() {
		t.Fatal("группа распалась")
	}
	oldBranch := history.Reference()
	if err = history.Commit(ctx, 4, base.Reference(), one.Reference(), 11); err != nil {
		t.Fatal(err)
	}
	if err = history.Redo(ctx, 5); err == nil {
		t.Fatal("заброшенная ветвь стала текущим redo")
	}
	old, err := doc.LoadHistory(ctx, s, oldBranch)
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Redo(ctx, 4); err != nil || old.Snapshot().Root != two.Reference() {
		t.Fatal("ссылки прежней истории потеряны", err)
	}
}

func TestCancelDuringHistorySyncPublishesNeitherDocumentNorHistory(t *testing.T) {
	ctx := context.Background()
	pages, backend := testPageStore(t)
	base := rootFor(t, pages, piece(1, 2))
	history, err := doc.CreateHistory(ctx, pages, 1, base.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	document, err := doc.NewDocument(doc.DocumentOptions{ID: 1, RootID: base.ID(), HistoryID: 1, Mode: doc.EditFull, Format: base.Format(), Recovery: doc.Protected})
	if err != nil {
		t.Fatal(err)
	}
	p := position(base, 1, 2)
	tx, err := doc.PrepareTransaction(ctx, document, base, doc.DocRange{Start: p, End: p}, stream(piece(2, 1)), base.Format(), nil)
	if err != nil {
		t.Fatal(err)
	}
	before, historyBefore := document.Snapshot(), history.Snapshot()
	ref := history.Reference()
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	backend.onSync = cancel
	if err = tx.Commit(cancelCtx, document, history, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if document.Snapshot() != before || history.Snapshot() != historyBefore || history.Reference() != ref {
		t.Fatal("отменённая подготовка опубликована")
	}
}

func TestHistoryUsesDurableRootsForGlobalUndoRedo(t *testing.T) {
	s, _ := testPageStore(t)
	base := rootFor(t, s, piece(1, 3))
	history, err := doc.CreateHistory(context.Background(), s, 1, base.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	current := base
	p := position(current, 1, 3)
	after, err := current.Splice(context.Background(), 2, doc.DocRange{Start: p, End: p}, stream(piece(2, 2)), current.Format(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = history.Commit(context.Background(), 1, current.Reference(), after.Reference(), 10); err != nil {
		t.Fatal(err)
	}
	if history.Snapshot().Root != after.Reference() || history.Snapshot().Revision != 2 {
		t.Fatal(history.Snapshot())
	}
	if err = history.Undo(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if history.Snapshot().Root != base.Reference() || history.Snapshot().Revision != 3 {
		t.Fatal("undo не создаёт revision", history.Snapshot())
	}
	if err = history.Redo(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	if history.Snapshot().Root != after.Reference() || history.Snapshot().Revision != 4 {
		t.Fatal(history.Snapshot())
	}
	loaded, err := doc.LoadHistory(context.Background(), s, history.Reference())
	if err != nil || loaded.Snapshot() != history.Snapshot() {
		t.Fatal("дисковая история потеряна", err)
	}
	if err = loaded.Undo(context.Background(), 2); !errors.Is(err, doc.ErrStale) {
		t.Fatal("устаревший undo принят", err)
	}
}

func TestHistoryCommitFailureRetainsLastCursorAndRedo(t *testing.T) {
	s, b := testPageStore(t)
	base := rootFor(t, s, piece(1, 3))
	history, err := doc.CreateHistory(context.Background(), s, 1, base.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	before := history.Snapshot()
	ref := history.Reference()
	b.failSync = true
	if err = history.Commit(context.Background(), 1, base.Reference(), base.Reference(), 12); err == nil {
		t.Fatal("ошибка Sync потеряна")
	}
	if history.Snapshot() != before || history.Reference() != ref {
		t.Fatal("неподтверждённая история опубликована")
	}
	b.failSync = false
	loaded, err := doc.LoadHistory(context.Background(), s, ref)
	if err != nil || loaded.Snapshot() != before {
		t.Fatal("durable cursor потерян", err)
	}
}
