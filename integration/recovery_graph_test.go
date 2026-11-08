//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestRecoveryGraphIncrementalValidationUsesDiskMarksAndKeepsPrefix(t *testing.T) {
	ctx := context.Background()
	backend := newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, backend, 1024)
	if err != nil {
		t.Fatal(err)
	}
	catalogue, err := document.CreateStoreCatalogue(ctx, pages, 1)
	if err != nil {
		t.Fatal(err)
	}
	makePiece := func(id uint64) document.Piece {
		builder, err := document.NewStoreBuilder(ctx, pages, newEditorPages(t), id, 1, document.AddPiece, document.UTF8)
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
		catalogue, err = catalogue.Put(ctx, store.Descriptor().Seal)
		if err != nil {
			t.Fatal(err)
		}
		piece, err := store.Piece(0, 1, document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		return piece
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
	verifier, err := document.NewGraphVerifier(ctx, pages, newEditorPages(t), newEditorPages(t))
	if err != nil {
		t.Fatal(err)
	}
	seeds := func(ctx context.Context, visit func(document.RetainedPage) error) error {
		for _, item := range []document.RetainedPage{{Ref: root.Reference(), Kind: document.RootPage}, {Ref: history.Reference(), Kind: document.HistoryPage}, {Ref: catalogue.Reference(), Kind: document.CataloguePage}} {
			if err := visit(item); err != nil {
				return err
			}
		}
		return nil
	}
	resolve := func(ctx context.Context, piece document.Piece) (document.StoreDescriptor, error) {
		return catalogue.ResolvePiece(ctx, piece)
	}
	if err = verifier.Validate(ctx, seeds, resolve); err != nil {
		t.Fatal(err)
	}
	for revision := document.Revision(2); revision <= 65; revision++ {
		piece := makePiece(uint64(revision))
		at, err := root.PositionAtStoredOffset(ctx, root.Stats().StoredBytes)
		if err != nil {
			t.Fatal(err)
		}
		next, err := root.Splice(ctx, revision, document.DocRange{Start: at, End: at}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }}, format, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = history.Commit(ctx, revision-1, root.Reference(), next.Reference(), uint64(revision)); err != nil {
			t.Fatal(err)
		}
		root = next
		before := verifier.VerifiedPages()
		if err = verifier.Validate(ctx, seeds, resolve); err != nil {
			t.Fatal(revision, err)
		}
		if verifier.VerifiedPages()-before > 128 {
			t.Fatal("повторный полный обход вместо новых pages", revision, verifier.VerifiedPages()-before)
		}
	}
	verified, reads := verifier.VerifiedPages(), backend.reads
	if err = verifier.Validate(ctx, seeds, resolve); err != nil || verifier.VerifiedPages() != verified || backend.reads != reads {
		t.Fatal("повторно прочитан immutable граф", err)
	}
	wrong := root.Reference()
	wrong.Checksum[0] ^= 1
	invalid := func(ctx context.Context, visit func(document.RetainedPage) error) error {
		return visit(document.RetainedPage{Ref: wrong, Kind: document.RootPage})
	}
	if err = verifier.Validate(ctx, invalid, resolve); !errors.Is(err, document.ErrCorruptPage) {
		t.Fatal(err)
	}
	if err = verifier.Validate(ctx, seeds, resolve); !errors.Is(err, document.ErrStoreFailed) {
		t.Fatal("verifier после ошибки повторил работу", err)
	}
	if _, err = document.LoadRoot(ctx, pages, root.Reference()); err != nil {
		t.Fatal("прежний проверенный root потерян", err)
	}
}

type damagedClone struct{ *actionPageBackend }

func (d damagedClone) WriteAt(ctx context.Context, p []byte, offset int64) (int, error) {
	n, err := d.actionPageBackend.WriteAt(ctx, p, offset)
	if err == nil && offset == 0 && n > 0 {
		_, err = d.file.WriteAt([]byte{0}, 0)
	}
	return n, err
}
func TestRecoveryMetadataCloneDoesNotTruncateSourceAndRechecksBytes(t *testing.T) {
	ctx := context.Background()
	backend := newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, backend, 1024)
	if err != nil {
		t.Fatal(err)
	}
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{})
	if err != nil {
		t.Fatal(err)
	}
	size, err := backend.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, size)
	if _, err = backend.ReadAt(ctx, raw, 0); err != nil {
		t.Fatal(err)
	}
	tail := bytes.Repeat([]byte{7}, 17)
	if _, err = backend.file.WriteAt(tail, int64(size)); err != nil {
		t.Fatal(err)
	}
	readonly, err := document.OpenRecoveryPageStore(ctx, backend, 1024)
	if err != nil {
		t.Fatal(err)
	}
	target := newEditorPages(t)
	result, err := readonly.CloneRecoveryPages(ctx, target, nil)
	if err != nil || result.Bytes != size || result.TailIgnored != 17 || result.SHA256 != sha256.Sum256(raw) {
		t.Fatal(result, err)
	}
	copied, err := document.OpenPageStore(ctx, target, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = document.LoadRoot(ctx, copied, root.Reference()); err != nil {
		t.Fatal(err)
	}
	if current, err := backend.Size(ctx); err != nil || current != size+17 {
		t.Fatal("оригинал усечён", current, err)
	}
	for _, mode := range []string{"reread", "sync", "cancel", "short-read"} {
		t.Run(mode, func(t *testing.T) {
			clone := newEditorPages(t)
			var dst document.PageBackend = clone
			ctx := ctx
			switch mode {
			case "reread":
				dst = damagedClone{clone}
			case "sync":
				clone.failSync = true
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "short-read":
				if err := backend.file.Truncate(1); err != nil {
					t.Fatal(err)
				}
			}
			_, err := readonly.CloneRecoveryPages(ctx, dst, nil)
			if err == nil {
				t.Fatal("некорректный clone принят")
			}
			if mode == "short-read" && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal(err)
			}
		})
	}
}
