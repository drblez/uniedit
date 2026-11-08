//go:build integration

package integration_test

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

type actionPageBackend struct {
	file     *os.File
	reads    int
	failSync bool
}

func newEditorPages(t *testing.T) *actionPageBackend {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "root-pages-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	return &actionPageBackend{file: file}
}
func (b *actionPageBackend) Size(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := b.file.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(info.Size()), nil
}
func (b *actionPageBackend) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b.reads++
	return b.file.ReadAt(p, offset)
}
func (b *actionPageBackend) WriteAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return b.file.WriteAt(p, offset)
}
func (b *actionPageBackend) Sync(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.failSync {
		return io.ErrClosedPipe
	}
	return b.file.Sync()
}

// Начальные регрессии US1: выбор всего root и отказ до Commit. GUI Save,
// clipboard и полный SC-016 добавляются при подключении actions/serializer.
func TestEditorWholeRootSelectionSpansUnloadedPieces(t *testing.T) {
	ctx := context.Background()
	metadata := newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	var index uint64
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{Count: 4095, Next: func(context.Context) (document.Piece, error) {
		index++
		return document.Piece{StoreID: index, Generation: 1, StoreBytes: 8, Length: 8, Encoding: document.UTF8, Kind: document.BasePiece}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	provenance, err := document.NewProvenance(root)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := provenance.WholeRange(ctx)
	if err != nil || whole.Start.PieceID != 1 || whole.End.PieceID != 4095 || whole.End.Offset != 8 {
		t.Fatal(whole, err)
	}
	// Отображается только маленькое окно возле конца. Выделение остаётся глобальным.
	span := document.DocRange{Start: document.DocPosition{RootID: root.ID(), PieceID: 4090, Offset: 3}, End: whole.End}
	before := metadata.reads
	var got []document.RawRange
	if err = provenance.WalkRange(ctx, span, func(raw document.RawRange) error { got = append(got, raw); return nil }); err != nil {
		t.Fatal(err)
	}
	if metadata.reads-before > 64 || len(got) != 6 || got[0].Piece.Start != 3 || got[0].Piece.Length != 5 || got[5].Range.End != whole.End {
		t.Fatal("viewport разворачивает root/теряет raw координаты", metadata.reads-before, got)
	}
	stale := span
	stale.End.RootID++
	if err = provenance.WalkRange(ctx, stale, func(document.RawRange) error { return nil }); !errors.Is(err, document.ErrStale) {
		t.Fatal(err)
	}
}

func TestEditorReadOnlyAndStorageFailureCannotPublishPreparedEdit(t *testing.T) {
	for _, failStorage := range []bool{false, true} {
		ctx := context.Background()
		backend := newEditorPages(t)
		pages, err := document.OpenPageStore(ctx, backend, 16<<10)
		if err != nil {
			t.Fatal(err)
		}
		root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{})
		if err != nil {
			t.Fatal(err)
		}
		history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: root.ID(), HistoryID: 1, Mode: document.EditFull, Format: root.Format(), Recovery: document.Protected})
		if err != nil {
			t.Fatal(err)
		}
		anchor := document.DocPosition{RootID: root.ID(), PieceID: 1}
		tx, err := document.PrepareTransaction(ctx, doc, root, document.DocRange{Start: anchor, End: anchor}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) {
			return document.Piece{StoreID: 1, Generation: 1, StoreBytes: 1, Length: 1, Encoding: document.UTF8, Kind: document.AddPiece}, nil
		}}, root.Format(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if failStorage {
			backend.failSync = true
		} else if err = doc.SetMode(document.Browse); err != nil {
			t.Fatal(err)
		}
		before, head := doc.Snapshot(), history.Reference()
		if err = tx.Commit(ctx, doc, history, 1); err == nil {
			t.Fatal("небезопасный Commit принят")
		}
		if doc.Snapshot() != before || history.Reference() != head {
			t.Fatal("неудачный Commit опубликовал состояние")
		}
	}
}
