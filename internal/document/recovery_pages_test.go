package document_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
)

func TestRecoveryPageStoreReadsConfirmedRootsWithoutRewritingPartialTail(t *testing.T) {
	ctx := context.Background()
	pages, backend := testPageStore(t)
	root := rootFor(t, pages, piece(1, 12), piece(2, 6))
	history, err := doc.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	info, err := backend.file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backend.file.WriteAt(make([]byte, 137), info.Size()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(backend.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = doc.OpenPageStore(ctx, backend, 16<<10); !errors.Is(err, doc.ErrCorruptPage) {
		t.Fatal("writable store принял спорный хвост", err)
	}
	recovery, err := doc.OpenRecoveryPageStore(ctx, backend, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	if stats := recovery.Stats(); !stats.ReadOnly || stats.TailBytes != 137 || stats.Pages != uint64(info.Size()/doc.PageBytes) {
		t.Fatal(stats)
	}
	loaded, err := doc.LoadRoot(ctx, recovery, root.Reference())
	if err != nil || loaded.Stats() != root.Stats() {
		t.Fatal(loaded, err)
	}
	if _, err = doc.LoadHistory(ctx, recovery, history.Reference()); err != nil {
		t.Fatal(err)
	}
	writes := backend.writes
	if _, err = doc.CreateRoot(ctx, recovery, 2, root.Format(), doc.PieceStream{}); !errors.Is(err, doc.ErrReadOnly) {
		t.Fatal("recovery изменил исходные pages", err)
	}
	if err = recovery.Sync(ctx); !errors.Is(err, doc.ErrReadOnly) || backend.writes != writes {
		t.Fatal(err)
	}
	after, err := os.ReadFile(backend.file.Name())
	if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("хвост автоматически усечён/перезаписан", err)
	}
}

// TestPinnedPagesIgnoreConcurrentAppend читает закреплённый root независимо от
// новых полных страниц и оборванного append, запрещая доступ к более позднему root.
func TestPinnedPagesIgnoreConcurrentAppend(t *testing.T) {
	pages, backend := testPageStore(t)
	first := rootFor(t, pages, piece(1, 12))
	count := pages.Stats().Pages
	second, err := doc.CreateRoot(t.Context(), pages, 2, first.Format(), stream(piece(2, 30)))
	if err != nil {
		t.Fatal(err)
	}
	info, err := backend.file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backend.file.WriteAt([]byte("draft"), info.Size()); err != nil {
		t.Fatal(err)
	}
	pinned, err := doc.OpenPinnedPageStore(t.Context(), backend, 16<<10, count)
	if err != nil || pinned.Stats().Pages != count || !pinned.Stats().ReadOnly || pinned.Stats().TailBytes != 0 {
		t.Fatal(pinned, err)
	}
	if loaded, err := doc.LoadRoot(t.Context(), pinned, first.Reference()); err != nil || loaded.ID() != first.ID() {
		t.Fatal(loaded, err)
	}
	if _, err := doc.LoadRoot(t.Context(), pinned, second.Reference()); err == nil {
		t.Fatal("новый root вышел за snapshot prefix")
	}
}
