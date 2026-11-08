//go:build integration

package integration_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestCompactionSparsePagesRetainUndoRedoPinsAndIDs(t *testing.T) {
	ctx := context.Background()
	original := newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, original, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	stores := map[uint64]*document.ImmutableStore{}
	piece := func(id uint64) document.Piece {
		builder, err := document.NewStoreBuilder(ctx, pages, newEditorPages(t), id, 1, document.BasePiece, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(ctx, []byte{'a'}); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stores[id] = store
		p, err := store.Piece(0, 1, document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	stream := func(p document.Piece) document.PieceStream {
		return document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return p, nil }}
	}
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	root, err := document.CreateRoot(ctx, pages, 1, format, stream(piece(1)))
	if err != nil {
		t.Fatal(err)
	}
	history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	roots := []document.PageRef{root.Reference()}
	for id := uint64(2); id < 8; id++ {
		at, err := root.PositionAtStoredOffset(ctx, root.Stats().StoredBytes)
		if err != nil {
			t.Fatal(err)
		}
		next, err := root.Splice(ctx, document.Revision(id), document.DocRange{Start: at, End: at}, stream(piece(id)), format, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = history.Commit(ctx, document.Revision(id-1), root.Reference(), next.Reference(), id); err != nil {
			t.Fatal(err)
		}
		root = next
		roots = append(roots, root.Reference())
	}
	if err = history.Undo(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if err = history.Undo(ctx, 8); err != nil {
		t.Fatal(err)
	}
	// Отдельный frozen root не включён в active history.
	pin, err := document.CreateRoot(ctx, pages, 1, format, stream(piece(100)))
	if err != nil {
		t.Fatal(err)
	}
	// Draft от отменённой операции оставляет недостижимые страницы выше всех heads.
	orphan, err := document.CreateRoot(ctx, pages, 1, format, stream(piece(101)))
	if err != nil {
		t.Fatal(err)
	}
	oldBytes, err := original.file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	source, err := document.OpenRecoveryPageStore(ctx, original, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	target, marks := newEditorPages(t), newEditorPages(t)
	rootsInput := func(ctx context.Context, visit func(document.RetainedPage) error) error {
		for _, p := range []document.RetainedPage{{Ref: history.Reference(), Kind: document.HistoryPage}, {Ref: roots[0], Kind: document.RootPage}, {Ref: pin.Reference(), Kind: document.RootPage}} {
			if err := visit(p); err != nil {
				return err
			}
		}
		return nil
	}
	resolver := func(ctx context.Context, p document.Piece) (document.StoreDescriptor, error) {
		store := stores[p.StoreID]
		if store == nil {
			return document.StoreDescriptor{}, document.ErrStale
		}
		if err := store.Verify(ctx, nil); err != nil {
			return document.StoreDescriptor{}, err
		}
		return store.Descriptor(), nil
	}
	stats, err := source.CompactPages(ctx, target, marks, rootsInput, resolver, nil)
	if err != nil || stats.Copied == 0 || stats.Discarded == 0 || stats.Copied+stats.Discarded != stats.HighWater {
		t.Fatal(stats, err)
	}
	compacted, err := document.OpenPageStore(ctx, target, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := document.LoadHistory(ctx, compacted, history.Reference())
	if err != nil {
		t.Fatal(err)
	}
	if restored.Snapshot() != history.Snapshot() {
		t.Fatal("история/адреса изменены")
	}
	retained := map[document.PageRef]bool{}
	if err = restored.WalkRoots(ctx, func(r document.PageRef) error { retained[r] = true; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, ref := range roots {
		if !retained[ref] {
			t.Fatal("undo/redo root потерян", ref)
		}
		if _, err = document.LoadRoot(ctx, compacted, ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = document.LoadRoot(ctx, compacted, pin.Reference()); err != nil {
		t.Fatal("snapshot pin потерян", err)
	}
	if _, err = document.LoadRoot(ctx, compacted, orphan.Reference()); !errors.Is(err, document.ErrCorruptPage) {
		t.Fatal("orphan скопирован", err)
	}
	for i := 0; i < 2; i++ {
		if err = restored.Redo(ctx, restored.Snapshot().Revision); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 6; i++ {
		if err = restored.Undo(ctx, restored.Snapshot().Revision); err != nil {
			t.Fatal(err)
		}
	}
	if compacted.Stats().Pages <= stats.HighWater {
		t.Fatal("high-water ID повторно использован")
	}
	after, err := original.file.Stat()
	if err != nil || after.Size() != oldBytes.Size() {
		t.Fatal("исходное поколение изменено", err)
	}
}

func TestCompactionFailureCannotChangeOriginalOrPublishDraft(t *testing.T) {
	ctx := context.Background()
	original := newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, original, 1024)
	if err != nil {
		t.Fatal(err)
	}
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{})
	if err != nil {
		t.Fatal(err)
	}
	source, err := document.OpenRecoveryPageStore(ctx, original, 1024)
	if err != nil {
		t.Fatal(err)
	}
	seeds := func(ctx context.Context, visit func(document.RetainedPage) error) error {
		return visit(document.RetainedPage{Ref: root.Reference(), Kind: document.RootPage})
	}
	resolver := func(context.Context, document.Piece) (document.StoreDescriptor, error) {
		t.Fatal("пустой root запросил store")
		return document.StoreDescriptor{}, io.ErrUnexpectedEOF
	}
	for _, scenario := range []string{"sync", "cancel", "checksum", "kind", "reread"} {
		t.Run(scenario, func(t *testing.T) {
			target, marks := newEditorPages(t), newEditorPages(t)
			input := seeds
			runCtx := ctx
			var progress func(document.CompactStats) error
			switch scenario {
			case "sync":
				target.failSync = true
			case "cancel":
				var cancel context.CancelFunc
				runCtx, cancel = context.WithCancel(ctx)
				cancel()
			case "checksum":
				input = func(ctx context.Context, visit func(document.RetainedPage) error) error {
					if err := seeds(ctx, visit); err != nil {
						return err
					}
					wrong := root.Reference()
					wrong.Checksum[0] ^= 1
					return visit(document.RetainedPage{Ref: wrong, Kind: document.RootPage})
				}
			case "kind":
				input = func(ctx context.Context, visit func(document.RetainedPage) error) error {
					if err := seeds(ctx, visit); err != nil {
						return err
					}
					return visit(document.RetainedPage{Ref: root.Reference(), Kind: document.HistoryPage})
				}
			case "reread":
				progress = func(document.CompactStats) error { _, err := target.file.WriteAt([]byte{0}, 0); return err }
			}
			if _, err := source.CompactPages(runCtx, target, marks, input, resolver, progress); err == nil {
				t.Fatal("повреждённый draft принят")
			}
			if _, err := document.LoadRoot(ctx, pages, root.Reference()); err != nil {
				t.Fatal("источник повреждён", err)
			}
		})
	}
}
