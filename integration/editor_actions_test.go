//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"io"
	"os"
	"strings"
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

// Регрессии глобального выделения и отказа до Commit. Полная пользовательская
// приёмка SC-016 выполняется в T061 после подключения GUI действий.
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

type actionStores map[uint64]*document.ImmutableStore

func (s actionStores) WithPiece(ctx context.Context, piece document.Piece, use func(*document.ImmutableStore) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store := s[piece.StoreID]
	if store == nil {
		return document.ErrStale
	}
	return use(store)
}

// Проверяется контракт действий над всем root. Реальный системный clipboard,
// клавиши и диалоги проверяются отдельно в T061/T142.
func TestEditorCopyCutPasteUndoSaveAndProjectionShareWholeRoot(t *testing.T) {
	ctx := context.Background()
	pages, err := document.OpenPageStore(ctx, newEditorPages(t), 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	stores := actionStores{}
	makePiece := func(id uint64, text string, kind document.PieceKind) document.Piece {
		builder, err := document.NewStoreBuilder(ctx, pages, newEditorPages(t), id, 1, kind, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(ctx, []byte(text)); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stores[id] = store
		piece, err := store.Piece(0, uint64(len(text)), document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		return piece
	}
	format := document.Format{Encoding: document.UTF8, BOM: true, InsertionEOL: document.CRLF}
	texts := []string{"начало\r\n", "середина🙂\n", "конец\r"}
	pieces := make([]document.Piece, len(texts))
	for i, text := range texts {
		pieces[i] = makePiece(uint64(i+1), text, document.BasePiece)
	}
	index := 0
	root, err := document.CreateRoot(ctx, pages, 1, format, document.PieceStream{Count: uint64(len(pieces)), Next: func(context.Context) (document.Piece, error) { p := pieces[index]; index++; return p, nil }})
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
	initialRoot := root.ID()
	retainer := &rootRetention{}
	serialize := func(expected string) {
		t.Helper()
		snapshot, err := document.FreezeRoot(ctx, doc, root, history, retainer)
		if err != nil {
			t.Fatal(err)
		}
		codec, err := source.NewRootSerializer(stores)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		err = snapshot.Serialize(ctx, codec, func(data []byte) error { _, err := output.Write(data); return err })
		if err != nil {
			t.Fatal(err)
		}
		if err = snapshot.Close(); err != nil {
			t.Fatal(err)
		}
		if output.String() != "\xef\xbb\xbf"+expected || retainer.active != 0 {
			t.Fatal("Save ограничен окном/теряет BOM/EOL или pin", output.String(), retainer.active)
		}
	}
	whole := func() document.DocRange {
		t.Helper()
		p, err := document.NewProvenance(root)
		if err != nil {
			t.Fatal(err)
		}
		r, err := p.WholeRange(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	selection := whole()
	logical, err := view.New(view.ViewState{ID: 1, DocumentID: 1, RootID: root.ID(), Revision: 1, Mode: view.Edit, Projection: view.Full, Cursor: selection.End, Viewport: document.DocPosition{RootID: root.ID(), PieceID: 2}, Selection: view.Selection{Active: true, Range: selection}})
	if err != nil {
		t.Fatal(err)
	}
	originalView, head := logical.Snapshot(), history.Reference()
	for _, projection := range []view.Projection{view.Windowed, view.Full, view.Windowed} {
		mode := document.EditWindowed
		if projection == view.Full {
			mode = document.EditFull
		}
		if err = doc.SetMode(mode); err != nil {
			t.Fatal(err)
		}
		if err = logical.SwitchProjection(1, projection); err != nil {
			t.Fatal(err)
		}
		state := logical.Snapshot()
		state.Projection = originalView.Projection
		if state != originalView || history.Reference() != head {
			t.Fatal("смена окна изменила текстовые координаты или историю")
		}
		serialize(strings.Join(texts, ""))
	}
	provenance, err := document.NewProvenance(root)
	if err != nil {
		t.Fatal(err)
	}
	var copied strings.Builder
	if err = source.ReadRootRunes(ctx, provenance, selection, stores, func(r source.RootRune) error { copied.WriteRune(r.Value); return nil }); err != nil {
		t.Fatal(err)
	}
	if copied.String() != strings.Join(texts, "") {
		t.Fatal("копирование обрезано native окном")
	}
	// Cut всего глобального выделения — один Commit и одна группа undo.
	tx, err := document.PrepareTransaction(ctx, doc, root, selection, document.PieceStream{}, format, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx, doc, history, 1); err != nil {
		t.Fatal(err)
	}
	root = tx.Root()
	serialize("")
	// Paste возвращает текст через immutable add store, а не буфер Scintilla.
	insert := makePiece(4, copied.String(), document.AddPiece)
	tx, err = document.PrepareTransaction(ctx, doc, root, whole(), document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return insert, nil }}, format, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx, doc, history, 2); err != nil {
		t.Fatal(err)
	}
	root = tx.Root()
	serialize(copied.String())
	for _, expected := range []string{"", copied.String()} {
		if err = document.UndoDocument(ctx, doc, history, doc.Snapshot().Revision); err != nil {
			t.Fatal(err)
		}
		root, err = document.LoadRoot(ctx, pages, history.Snapshot().Root)
		if err != nil {
			t.Fatal(err)
		}
		serialize(expected)
	}
	if root.ID() != initialRoot || doc.Snapshot().Dirty {
		t.Fatal("Undo не вернул исходный savepoint")
	}
	for _, expected := range []string{"", copied.String()} {
		if err = document.RedoDocument(ctx, doc, history, doc.Snapshot().Revision); err != nil {
			t.Fatal(err)
		}
		root, err = document.LoadRoot(ctx, pages, history.Snapshot().Root)
		if err != nil {
			t.Fatal(err)
		}
		serialize(expected)
	}
	before, beforeHead := doc.Snapshot(), history.Reference()
	if _, err = document.PrepareTransaction(ctx, doc, root, selection, document.PieceStream{}, format, nil); !errors.Is(err, document.ErrStale) {
		t.Fatal("старое выделение принято", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = document.PrepareTransaction(cancelled, doc, root, whole(), document.PieceStream{}, format, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if doc.Snapshot() != before || history.Reference() != beforeHead {
		t.Fatal("отказ изменил опубликованное состояние")
	}
}
