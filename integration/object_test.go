//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestStateLogicalObjectsDoNotKeepDescriptorsPerDocument(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx = worker.WithOperationID(ctx, 1)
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
	root, err := pool.OpenStateRoot(ctx, filepath.Join(t.TempDir(), "state"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	objects := make([]*worker.Object, 40)
	for i := range objects {
		objects[i], err = root.CreateObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: uint64(i + 1), Generation: 1})
		if err != nil {
			t.Fatal(i, err)
		}
		if _, err = objects[i].WriteAt(ctx, []byte{byte(i)}, 0); err != nil {
			t.Fatal(i, err)
		}
		if err = objects[i].Sync(ctx); err != nil {
			t.Fatal(i, err)
		}
		objects[i].Seal()
	}
	for i, object := range objects {
		var data [1]byte
		if n, err := object.ReadAt(ctx, data[:], 0); err != nil || n != 1 || data[0] != byte(i) {
			t.Fatal(i, n, err)
		}
		if _, err := object.WriteAt(ctx, []byte("bad"), 0); !errors.Is(err, platform.ErrPermissions) {
			t.Fatal("sealed write", err)
		}
	}
	if err = root.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
