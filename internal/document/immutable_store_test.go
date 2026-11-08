package document_test

import (
	"context"
	"errors"
	"os"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
)

func TestImmutableStoreSealsDiskBytesAndRejectsFurtherWrites(t *testing.T) {
	ctx := context.Background()
	pages, _ := testPageStore(t)
	file, err := os.CreateTemp(t.TempDir(), "base")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	backend := &diskBackend{file: file}
	builder, err := doc.NewStoreBuilder(ctx, pages, backend, 1, 1, doc.BasePiece, doc.UTF8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = builder.Append(ctx, []byte("raw\r\nbytes")); err != nil {
		t.Fatal(err)
	}
	store, err := builder.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = builder.Append(ctx, []byte("lost")); err == nil {
		t.Fatal("изменение sealed store разрешено")
	}
	ref := store.Descriptor().Seal
	loaded, err := doc.OpenImmutableStore(ctx, pages, backend, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err = loaded.Verify(ctx, nil); err != nil {
		t.Fatal(err)
	}
	piece, err := loaded.Piece(0, 10, doc.Count{}, doc.Count{})
	if err != nil || piece.StoreID != 1 || piece.Length != 10 {
		t.Fatal(piece, err)
	}
	if _, err = file.WriteAt([]byte("X"), 0); err != nil {
		t.Fatal(err)
	}
	if err = loaded.Verify(ctx, nil); !errors.Is(err, doc.ErrCorruptPage) {
		t.Fatal("порча immutable store не обнаружена", err)
	}
}
