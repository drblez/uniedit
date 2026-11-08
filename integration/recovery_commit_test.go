//go:build integration

package integration_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
)

type journalCallback func(context.Context, document.CommitPublication) error

func (j journalCallback) RecordCommit(ctx context.Context, p document.CommitPublication) error {
	return j(ctx, p)
}

func commitFixture(t *testing.T) (*document.Document, *document.Root, *document.History, *document.Transaction) {
	t.Helper()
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
	anchor := document.DocPosition{RootID: root.ID(), PieceID: 1}
	tx, err := document.PrepareTransaction(ctx, doc, root, document.DocRange{Start: anchor, End: anchor}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) {
		return document.Piece{StoreID: 1, Generation: 1, StoreBytes: 3, Length: 3, Encoding: document.UTF8, Kind: document.AddPiece}, nil
	}}, format, nil)
	if err != nil {
		t.Fatal(err)
	}
	return doc, root, history, tx
}

func TestRecoveryJournalCommitReservesPublicationAndCannotCancelAfterCommit(t *testing.T) {
	doc, root, history, tx := commitFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	before := doc.Snapshot()
	called := false
	journal := journalCallback(func(_ context.Context, p document.CommitPublication) error {
		called = true
		if p.DocumentID != 1 || p.Before.Root != root.Reference() || p.After.Root != tx.Root().Reference() || p.After.Revision != 2 {
			t.Fatal(p)
		}
		if doc.Snapshot() != before {
			t.Fatal("metadata lock удерживается/Commit опубликован до WAL")
		}
		if err := doc.SetMode(document.Browse); !errors.Is(err, document.ErrBusy) {
			t.Fatal("ReadOnly изменил зарезервированный Commit", err)
		}
		if err := history.Undo(context.Background(), 1); !errors.Is(err, document.ErrBusy) {
			t.Fatal("history изменилась во время WAL", err)
		}
		cancel()
		tx.Abort()
		return nil // Полный Commit подтверждён; Cancel пришёл после этой границы.
	})
	if err := tx.CommitWithJournal(ctx, doc, history, 7, journal); err != nil || !called || doc.Snapshot().RootID != tx.Root().ID() || !doc.Snapshot().Dirty {
		t.Fatal("поздняя отмена откатила Commit", err)
	}
	if err := doc.SetMode(document.EditWindowed); err != nil {
		t.Fatal("reservation не снята", err)
	}
}

type lostCommitReply struct{ *actionPageBackend }

func (b lostCommitReply) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	n, err := b.actionPageBackend.WriteAt(ctx, data, offset)
	if err == nil && len(data) > 32 && string(data[:4]) == "UEWF" && data[8] == 3 {
		return n, io.ErrClosedPipe
	}
	return n, err
}

func TestRecoveryWALBindsRootUndoRedoAndUncertainCommitNeverRetries(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		doc, root, history, tx := commitFixture(t)
		ctx := context.Background()
		file := newEditorPages(t)
		var backend document.PageBackend = file
		if uncertain {
			backend = lostCommitReply{file}
		}
		wal, err := session.CreateWAL(ctx, backend, session.WALBase{DocumentID: 1, Generation: 1, Sequence: 1, Revision: 1, Root: root.Reference(), History: history.Reference()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		journal := &session.Journal{Log: wal}
		before, head := doc.Snapshot(), history.Reference()
		err = tx.CommitWithJournal(ctx, doc, history, 1, journal)
		if uncertain {
			before.Recovery = document.ProtectionFailed
			if !errors.Is(err, document.ErrCommitUncertain) || doc.Snapshot() != before || history.Reference() != head || !wal.Snapshot().CommitUncertain {
				t.Fatal("неизвестный Commit выдан за чистую отмену/успех", err, wal.Snapshot())
			}
			if err = tx.CommitWithJournal(ctx, doc, history, 1, journal); !errors.Is(err, document.ErrInvalid) {
				t.Fatal("неизвестный Commit повторён", err)
			}
			if err = doc.SetRecovery(document.Protected); !errors.Is(err, document.ErrCommitUncertain) {
				t.Fatal("поздний ответ скрыл неизвестный Commit", err)
			}
			// После Wait отдельное обследование находит полный frame и сохраняет
			// его как отдельный вариант; текущий документ сам не переписывается.
			sink := &replayProbe{}
			result, replayErr := session.ReplayWAL(ctx, file, sink)
			if replayErr != nil || result.Last.AfterRoot != tx.Root().Reference() || doc.Snapshot() != before {
				t.Fatal(result, replayErr)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = document.UndoDocumentWithJournal(ctx, doc, history, 2, journal); err != nil || doc.Snapshot().RootID != root.ID() {
			t.Fatal(err)
		}
		if err = document.RedoDocumentWithJournal(ctx, doc, history, 3, journal); err != nil || doc.Snapshot().RootID != tx.Root().ID() {
			t.Fatal(err)
		}
		if wal.Snapshot().CommittedSequence != 4 || wal.Snapshot().DurableSequence != 1 {
			t.Fatal(wal.Snapshot())
		}
		if err = wal.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		sink := &replayProbe{}
		result, err := session.ReplayWAL(ctx, file, sink)
		if err != nil || result.Last.AfterRoot != history.Snapshot().Root || result.Last.History != history.Reference() || result.Commits != 3 {
			t.Fatal(result, err)
		}
	}
}
