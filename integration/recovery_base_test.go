//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

type baseInput struct {
	data   []byte
	reads  int
	change bool
}

func TestRecoveryPreparedBaseUsesRealWorkers(t *testing.T) {
	workerPath := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(workerPath) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	base, err := os.MkdirTemp("", "uniedit-base-")
	if err != nil {
		t.Fatal(err)
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := worker.NewPool(workerPath, worker.DefaultIOPolicy())
	if err != nil {
		_ = os.RemoveAll(base)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
			return
		}
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 700)
	raw := append([]byte{0xef, 0xbb, 0xbf}, bytes.Repeat([]byte("я😀\r\n"), 10000)...)
	path := filepath.Join(base, "original.txt")
	if err = os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	resources := []worker.ResourceKey{{Generation: 1}}
	input, err := pool.OpenSource(ctx, worker.ViewportRole, path, resources)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := input.SourceMetadata(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := source.SourceVersion{Generation: 1, Identity: observed.Identity, Size: observed.Size, Modified: observed.Modified}
	directory, err := pool.OpenStateRoot(ctx, filepath.Join(base, "profile"), resources)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	data, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.BaseObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	format := document.Format{Encoding: document.UTF8, BOM: true, InsertionEOL: document.CRLF}
	builder, err := document.NewStoreBuilder(ctx, pages, data, 1, 1, document.BasePiece, format.Encoding)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: 900, SourceID: 1, Mode: document.Browse, Format: format, Recovery: document.NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	before := doc.Snapshot()
	prepared, err := session.PrepareBase(ctx, input, expected, builder, 2, format, nil)
	if err != nil || doc.Snapshot() != before || prepared.Store.Descriptor().Hash != sha256.Sum256(raw) || prepared.EOL.CRLF != 10000 {
		t.Fatal("Browse/снимок изменены при подготовке", err)
	}
	if err = input.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	read := make([]byte, len(raw))
	if _, err = prepared.Store.ReadAt(ctx, read, 0); err != nil || !bytes.Equal(read, raw) {
		t.Fatal("raw база зависит от удалённого источника", err)
	}
	for _, close := range []func(context.Context) error{data.Close, metadata.Close, directory.Close} {
		if err = close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecoveryEmptyBaseAndCancelledPreparation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	metadata, data := newEditorPages(t), newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	format := document.Format{Encoding: document.UTF16BE, BOM: true, InsertionEOL: document.LF}
	builder, err := document.NewStoreBuilder(ctx, pages, data, 1, 1, document.BasePiece, format.Encoding)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := session.PrepareEmptyBase(ctx, builder, 1, format)
	if err != nil || empty.Root.Stats().Pieces != 0 || empty.Store.Descriptor().Bytes != 2 {
		t.Fatal("пустой документ потерял BOM", err)
	}
	other := newEditorPages(t)
	builder, err = document.NewStoreBuilder(ctx, pages, other, 2, 1, document.BasePiece, document.UTF8)
	if err != nil {
		t.Fatal(err)
	}
	input := &baseInput{data: []byte("line\n")}
	prepared, err := session.PrepareBase(ctx, input, baseTestVersion(5), builder, 2, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, func(session.BaseProgress) error { cancel(); return ctx.Err() })
	if !errors.Is(err, context.Canceled) || prepared != nil || string(input.data) != "line\n" {
		t.Fatal(prepared, err)
	}
}

func (b *baseInput) ReadAt(_ context.Context, data []byte, offset int64) (int, error) {
	b.reads++
	n, err := bytes.NewReader(b.data).ReadAt(data, offset)
	if b.change && b.reads == 1 {
		b.data = bytes.Repeat([]byte("X"), len(b.data))
	}
	return n, err
}
func (b *baseInput) SourceMetadata(context.Context) (source.Metadata, error) {
	return source.Metadata{Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: uint64(len(b.data)), Regular: true, Volume: source.Ext4, Permissions: source.Permissions{Readable: true}}, nil
}
func baseTestVersion(bytes uint64) source.SourceVersion {
	return source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: bytes}
}

func TestRecoveryAutonomousBaseCopiesRawAndCountsWithoutIndex(t *testing.T) {
	ctx := context.Background()
	format := document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.CRLF}
	raw := []byte{0xff, 0xfe, 0x41, 0, 13, 0, 10, 0, 0x4f, 4, 10, 0, 13, 0}
	input := &baseInput{data: bytes.Clone(raw)}
	metadata, data := newEditorPages(t), newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	builder, err := document.NewStoreBuilder(ctx, pages, data, 1, 1, document.BasePiece, format.Encoding)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := session.PrepareBase(ctx, input, baseTestVersion(uint64(len(raw))), builder, 2, format, nil)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Root.Stats().StoredBytes != uint64(len(raw)-2) || prepared.Store.Descriptor().Hash != sha256.Sum256(raw) || !prepared.Version.HasFullHash || prepared.Version.FullHash != sha256.Sum256(raw) || prepared.EOL.CRLF != 1 || prepared.EOL.LF != 1 || prepared.EOL.CR != 1 {
		t.Fatal(prepared)
	}
	// Последующая порча/удаление user source не влияет на автономную базу.
	input.data = nil
	read := make([]byte, len(raw))
	if _, err = prepared.Store.ReadAt(ctx, read, 0); err != nil || !bytes.Equal(read, raw) {
		t.Fatal("база зависит от исходника", err)
	}
	provenance, err := document.NewProvenance(prepared.Root)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := provenance.WholeRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if whole.Start.Offset != 0 || whole.End.Offset != uint64(len(raw)-2) {
		t.Fatal(whole)
	}
	if err = provenance.WalkRange(ctx, whole, func(value document.RawRange) error {
		if value.Piece.Start != 2 {
			t.Fatal("BOM попал в текст", value)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestRecoveryBaseRefusesSourceChangeAndSyncFailure отвергает изменённый источник
// и отказ Sync. Неполная последовательность UTF-8 базу не отвергает: декодер
// выдаёт её недопустимыми байтами проекции, а raw база совпадает с источником.
func TestRecoveryBaseRefusesSourceChangeAndSyncFailure(t *testing.T) {
	for _, test := range []struct {
		name             string
		raw              []byte
		change, syncFail bool
		want             error
	}{
		{"changed-same-metadata", []byte("A\nB"), true, false, source.ErrStaleSource},
		{"malformed", []byte{0xf0, 0x9f}, false, false, nil},
		{"sync", []byte("A\nB"), false, true, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			metadata, data := newEditorPages(t), newEditorPages(t)
			pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
			if err != nil {
				t.Fatal(err)
			}
			builder, err := document.NewStoreBuilder(ctx, pages, data, 1, 1, document.BasePiece, document.UTF8)
			if err != nil {
				t.Fatal(err)
			}
			data.failSync = test.syncFail
			prepared, err := session.PrepareBase(ctx, &baseInput{data: bytes.Clone(test.raw), change: test.change}, baseTestVersion(uint64(len(test.raw))), builder, 2, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, nil)
			if test.name == "malformed" {
				if err != nil || prepared == nil || prepared.Store.Descriptor().Hash != sha256.Sum256(test.raw) || prepared.Root.Stats().StoredBytes != uint64(len(test.raw)) {
					t.Fatal(prepared, err)
				}
				return
			}
			if err == nil || prepared != nil || test.want != nil && !errors.Is(err, test.want) {
				t.Fatal(prepared, err)
			}
			if _, err = builder.Seal(ctx); !errors.Is(err, document.ErrStoreFailed) {
				t.Fatal("неудачная база может стать готовой", err)
			}
		})
	}
}
