//go:build integration

package app

import (
	"context"
	"os"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestSearchRootLoadsPinnedDirtySnapshotThroughWorker проверяет production
// reader protected metadata/base/add через Viewport, включая несохранённую правку.
func TestSearchRootLoadsPinnedDirtySnapshotThroughWorker(t *testing.T) {
	e, storage := testEditor(t, document.UTF16BE, "original\r\nother")
	span, err := e.MapUTF8Range(t.Context(), 0, 8)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Replace(t.Context(), e.Document.Snapshot().Revision, span, 7, func(send func([]byte) error) error { return send([]byte("dirty ERROR")) }); err != nil {
		t.Fatal(err)
	}
	state := e.Document.Snapshot()
	pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx := worker.WithOperationID(t.Context(), 1)
	path := t.TempDir()
	if err = os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := pool.OpenStateRoot(ctx, path, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	// Копируются только небольшие test fixtures, не production документ. State
	// worker создаёт те же capabilities, которые обычно создаёт PrepareEditor.
	for name, backend := range storage.files {
		file, err := dir.OpenObject(ctx, name, platform.CreateNew)
		if err != nil {
			t.Fatal(name, err)
		}
		for offset := 0; offset < len(backend.data); {
			end := min(len(backend.data), offset+64<<10)
			if _, err = file.WriteAt(ctx, backend.data[offset:end], int64(offset)); err != nil {
				t.Fatal(err)
			}
			offset = end
		}
		if err = file.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if err = file.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err = dir.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	version := search.SearchVersion{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision}
	input, err := OpenSearchRoot(ctx, pool, path, SearchRootBinding{Version: version, Metadata: platform.ObjectName{Kind: platform.RootObject, ID: uint64(state.ID), Generation: 1}, Root: e.Root.Reference(), Catalogue: e.Catalogue.Reference(), Pages: e.Pages.Stats().Pages}, nil)
	if input != nil {
		defer input.Close(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	err = input.Input.Scan(ctx, nil, nil, func(line search.PreparedLine) error {
		text := ""
		if err := line.Stream(ctx, func(data []byte) error { text += string(data); return nil }); err != nil {
			return err
		}
		if lines == 0 && text != "dirty ERROR" || lines == 1 && text != "other" {
			t.Fatal(lines, text)
		}
		lines++
		return nil
	})
	if err != nil || lines != 2 || e.Document.Snapshot() != state {
		t.Fatal(lines, err)
	}
}
