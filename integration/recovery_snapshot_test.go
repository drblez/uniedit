//go:build integration

package integration_test

import (
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

type rootLease struct {
	owner    *rootRetention
	released bool
}

func (l *rootLease) Release() error {
	if !l.released {
		l.owner.active--
		l.released = true
	}
	return nil
}

type rootRetention struct {
	active int
	onPin  func()
}

func (r *rootRetention) PinSnapshot(ctx context.Context, refs document.SnapshotReferences) (document.SnapshotLease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.active++
	if r.onPin != nil {
		r.onPin()
	}
	return &rootLease{owner: r}, nil
}

func TestRecoveryRootSnapshotPinsWholeRootAcrossEditAndUndo(t *testing.T) {
	ctx := context.Background()
	pages, err := document.OpenPageStore(ctx, newEditorPages(t), 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	root, err := document.CreateRoot(ctx, pages, 1, format, document.PieceStream{})
	if err != nil {
		t.Fatal(err)
	}
	history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: root.ID(), HistoryID: 1, Mode: document.EditFull, Format: format, Recovery: document.Protected})
	if err != nil {
		t.Fatal(err)
	}
	retention := &rootRetention{}
	snapshot, err := document.FreezeRoot(ctx, doc, root, history, retention)
	if err != nil || retention.active != 1 {
		t.Fatal(err, retention.active)
	}
	anchor := document.DocPosition{RootID: root.ID(), PieceID: 1}
	tx, err := document.PrepareTransaction(ctx, doc, root, document.DocRange{Start: anchor, End: anchor}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) {
		return document.Piece{StoreID: 1, Generation: 1, StoreBytes: 7, Length: 7, Encoding: document.UTF8, Kind: document.AddPiece}, nil
	}}, format, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx, doc, history, 1); err != nil {
		t.Fatal(err)
	}
	err = snapshot.Use(ctx, func(pinned *document.Root, saved document.DocumentSnapshot) error {
		if pinned != root || pinned.Stats().StoredBytes != 0 || saved.Revision != 1 || doc.Snapshot().RootID == pinned.ID() {
			t.Fatal("snapshot следовал за текущим root")
		}
		return doc.MarkSaved(saved)
	})
	if err != nil || !doc.Snapshot().Dirty {
		t.Fatal("поздняя правка ошибочно сохранена", err)
	}
	if err = document.UndoDocument(ctx, doc, history, 2); err != nil || doc.Snapshot().Dirty {
		t.Fatal("undo не вернул savepoint", err)
	}
	if err = snapshot.Close(); err != nil || retention.active != 0 {
		t.Fatal(err, retention.active)
	}
	if err = snapshot.Use(ctx, func(*document.Root, document.DocumentSnapshot) error { return nil }); !errors.Is(err, document.ErrSnapshotClosed) {
		t.Fatal(err)
	}
	if err = snapshot.Close(); err != nil {
		t.Fatal(err)
	}
	// Pin может занять время: metadata проверяется повторно после владения.
	retention.onPin = func() {
		if err = doc.Apply(doc.Snapshot().Revision, tx.Root().ID(), format); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = document.FreezeRoot(ctx, doc, root, history, retention); !errors.Is(err, document.ErrStale) || retention.active != 0 {
		t.Fatal("stale pin принят/утёк", err, retention.active)
	}
}
