package document_test

import (
	"context"
	"errors"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

func deltaFixture(t *testing.T) (*doc.Document, *doc.Root, *doc.History, *doc.PageStore, *view.ViewportPage) {
	t.Helper()
	pages, _ := testPageStore(t)
	root := rootFor(t, pages, piece(1, 3))
	history, err := doc.CreateHistory(context.Background(), pages, 7, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	document, err := doc.NewDocument(doc.DocumentOptions{ID: 8, RootID: root.ID(), HistoryID: 7, Mode: doc.EditWindowed, Format: root.Format(), Recovery: doc.Protected})
	if err != nil {
		t.Fatal(err)
	}
	start := position(root, 1, 0)
	builder, err := view.NewPageBuilder(view.ViewportRequest{DocumentID: 8, RootID: root.ID(), Revision: 1, WindowGeneration: 4, Start: start, PageBytes: 8192, FragmentBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if err = builder.Add(view.Fragment{Text: []byte("abc"), Range: doc.DocRange{Start: start, End: position(root, 1, 3)}, Encoding: doc.UTF8}); err != nil {
		t.Fatal(err)
	}
	page, err := builder.Finish(false)
	if err != nil {
		t.Fatal(err)
	}
	return document, root, history, pages, &page
}

func TestNativeDeltaUsesActualMapAndOneRootCommit(t *testing.T) {
	document, root, history, _, page := deltaFixture(t)
	controller, err := doc.NewDeltaController(8)
	if err != nil {
		t.Fatal(err)
	}
	proposal := doc.EditProposal{Seq: 1, ExpectedRevision: 1, WindowGeneration: 4, LocalRange: doc.LocalRange{Start: 1, End: 2}, GroupID: 77, Origin: doc.KeyboardEdit}
	delta, err := controller.Begin(document.Snapshot(), page, proposal)
	if err != nil {
		t.Fatal(err)
	}
	if delta.DocRange.Start.Offset != 1 || delta.DocRange.End.Offset != 2 {
		t.Fatal("native offset объявлен global", delta)
	}
	next, err := controller.Commit(context.Background(), delta, document, root, history, nil, asciiBoundary)
	if err != nil {
		t.Fatal(err)
	}
	if got := content(t, next, map[uint64]string{1: "abc"}); got != "ac" {
		t.Fatal(got)
	}
	if !document.Snapshot().Dirty || document.Snapshot().Revision != 2 {
		t.Fatal(document.Snapshot())
	}
	if err = doc.UndoDocument(context.Background(), document, history, 2); err != nil {
		t.Fatal(err)
	}
	if document.Snapshot().RootID != root.ID() || document.Snapshot().Dirty {
		t.Fatal("undo потерял исходный root")
	}
	if _, err = controller.Commit(context.Background(), delta, document, root, history, nil, asciiBoundary); !errors.Is(err, doc.ErrStale) {
		t.Fatal("повторный Commit принят", err)
	}
}

func TestNativeDeltaGapStaleAndFailureDoNotPublish(t *testing.T) {
	document, root, history, _, page := deltaFixture(t)
	controller, _ := doc.NewDeltaController(8)
	proposal := doc.EditProposal{Seq: 2, ExpectedRevision: 1, WindowGeneration: 4, LocalRange: doc.LocalRange{Start: 0, End: 1}, GroupID: 1, Origin: doc.IMEEdit}
	before, head := document.Snapshot(), history.Reference()
	if _, err := controller.Begin(before, page, proposal); !errors.Is(err, doc.ErrSequence) {
		t.Fatal("разрыв seq принят", err)
	}
	proposal.Seq = 1
	if _, err := controller.Begin(before, page, proposal); !errors.Is(err, doc.ErrSequence) {
		t.Fatal("ввод после разрыва не заблокирован", err)
	}
	if err := controller.Reconcile(4, 0); !errors.Is(err, doc.ErrStale) {
		t.Fatal("та же карта сняла блокировку", err)
	}
	if err := controller.Reconcile(5, 0); err != nil {
		t.Fatal(err)
	}
	page.WindowGeneration = 5
	page.WindowMap.Generation = 5
	proposal.WindowGeneration = 5
	delta, err := controller.Begin(before, page, proposal)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = controller.Commit(ctx, delta, document, root, history, nil, asciiBoundary); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if document.Snapshot() != before || history.Reference() != head {
		t.Fatal("отказ поменял документ/историю")
	}
	if _, err = controller.Begin(before, page, doc.EditProposal{Seq: 2, ExpectedRevision: 1, WindowGeneration: 5, GroupID: 2, Origin: doc.KeyboardEdit}); !errors.Is(err, doc.ErrSequence) {
		t.Fatal("после отказа не требуется restore", err)
	}
}

func TestNativeDeltaCannotDeleteAcrossSyntheticFragment(t *testing.T) {
	document, root, _, _, page := deltaFixture(t)
	page.WindowMap.Length = 5
	page.WindowMap.Segments = []doc.WindowSegment{
		{LocalStart: 0, LocalEnd: 1, Range: doc.DocRange{Start: position(root, 1, 0), End: position(root, 1, 1)}},
		{LocalStart: 1, LocalEnd: 3, Synthetic: true},
		{LocalStart: 3, LocalEnd: 5, Range: doc.DocRange{Start: position(root, 1, 1), End: position(root, 1, 3)}},
	}
	controller, _ := doc.NewDeltaController(8)
	_, err := controller.Begin(document.Snapshot(), page, doc.EditProposal{Seq: 1, ExpectedRevision: 1, WindowGeneration: 4, LocalRange: doc.LocalRange{Start: 0, End: 4}, GroupID: 1, Origin: doc.KeyboardEdit})
	if !errors.Is(err, doc.ErrSynthetic) {
		t.Fatal("внутренний synthetic segment не проверен", err)
	}
}

func TestInsertionPayloadAbove256MiBIsStreamedFromSealedDisk(t *testing.T) {
	document, root, history, pages, page := deltaFixture(t)
	_, backend := testPageStore(t)
	builder, err := doc.NewStoreBuilder(context.Background(), pages, backend, 9, 1, doc.AddPiece, doc.UTF8)
	if err != nil {
		t.Fatal(err)
	}
	const total = 257 << 20
	chunk := make([]byte, 256<<10)
	for i := range chunk {
		chunk[i] = 'x'
	}
	for offset := 0; offset < total; offset += len(chunk) {
		if _, err = builder.Append(context.Background(), chunk); err != nil {
			t.Fatal(err)
		}
	}
	sealed, err := builder.Seal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	controller, _ := doc.NewDeltaController(8)
	delta, err := controller.Begin(document.Snapshot(), page, doc.EditProposal{Seq: 1, ExpectedRevision: 1, WindowGeneration: 4, LocalRange: doc.LocalRange{Start: 1, End: 1}, GroupID: 1, Origin: doc.PasteEdit})
	if err != nil {
		t.Fatal(err)
	}
	next, err := controller.Commit(context.Background(), delta, document, root, history, sealed, asciiBoundary)
	if err != nil {
		t.Fatal(err)
	}
	if next.Stats().StoredBytes != total+3 || next.Stats().Pieces != 3 {
		t.Fatal(next.Stats())
	}
}
