//go:build integration

package integration_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestRemoteStoreCancelledOpenHasNoTypedNil проверяет границу RemoteFile/StoreFile:
// ошибка до получения capability не должна создавать владельца для deferred Close.
func TestRemoteStoreCancelledOpenHasNoTypedNil(t *testing.T) {
	f := newRemoteMatchFixture(t)
	directory, err := f.pool.OpenStateRoot(f.ctx, filepath.Join(f.state, "store"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	storage := app.RemoteEditStorage{Directory: directory, Pool: f.pool}
	file, err := storage.OpenStore(ctx, document.StoreDescriptor{Kind: document.BasePiece, ID: 1, Generation: 1})
	if file != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("capability=%T error=%v", file, err)
	}
}
