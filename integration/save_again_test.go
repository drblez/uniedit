//go:build integration && (linux || darwin)

package integration_test

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestSavedVersionAllowsNextSave проверяет, что второй Save сверяет опубликованный
// inode/full hash первого, а не считает собственную прошлую замену внешним конфликтом.
func TestSavedVersionAllowsNextSave(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx = worker.WithOperationID(ctx, 900)
	dir, path, _, version := localSaveFixture(t)
	pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		wait, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := pool.Wait(wait); err != nil {
			t.Error(err)
		}
	})
	state, err := pool.OpenStateRoot(ctx, filepath.Join(dir, "save-again"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 7, RootID: 1, HistoryID: 1, SourceID: 9, Mode: document.EditFull, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.Protected})
	if err != nil {
		t.Fatal(err)
	}
	for index, text := range []string{"first🙂\n", "second🙂\n"} {
		operation := uint64(901 + index)
		saveCtx := worker.WithOperationID(ctx, operation)
		options := platform.SaveOptions{Existing: true, Expected: version}
		binding := session.SaveBinding{Document: doc.Snapshot(), Root: recoveryRef(1), History: recoveryRef(2), Catalogue: recoveryRef(3), RecoveryGeneration: 1, Options: options}
		backend, err := state.BeginSave(saveCtx, path, platform.ObjectName{Kind: platform.SaveObject, ID: operation, Generation: 1}, binding)
		if err != nil {
			t.Fatal(err)
		}
		if _, known := backend.PublishedVersion(); known {
			t.Fatal("version before Save")
		}
		result, err := app.RunSave(saveCtx, operation, app.SaveImage{Snapshot: doc.Snapshot(), Stream: func(ctx context.Context, emit func([]byte) error) error { return emit([]byte(text)) }}, options, backend)
		if err != nil || result.Outcome != app.SaveSucceeded {
			t.Fatal(index, result, err)
		}
		published, known := backend.PublishedVersion()
		if !known || published.Identity == version.Identity || published.FullHash != sha256.Sum256([]byte(text)) {
			t.Fatal("неверная published version", known, published)
		}
		version = published
		if err = backend.Close(saveCtx); err != nil {
			t.Fatal(err)
		}
	}
	if err = state.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
