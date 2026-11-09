//go:build integration

package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestDerivedCacheCapabilitiesCannotRemoveRecovery проверяет реальные роли,
// собственный name barrier, запрет удаления открытого кэша и сохранность root.
func TestDerivedCacheCapabilitiesCannotRemoveRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = worker.WithOperationID(ctx, 1200)
	pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		pool.Stop()
		wait, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := pool.Wait(wait); err != nil {
			t.Error(err)
		}
	}()
	path := filepath.Join(t.TempDir(), "state")
	state, err := pool.OpenStateRoot(ctx, path, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	rootName := platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: 1}
	root, err := state.OpenObject(ctx, rootName, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = root.WriteAt(ctx, []byte("critical"), 0); err != nil {
		t.Fatal(err)
	}
	bulk, err := pool.OpenRootForRole(ctx, worker.BulkRole, path, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err = bulk.SyncCache(ctx); err == nil {
		t.Fatal("barrier без собственных cache writes")
	}
	name := platform.ObjectName{Kind: platform.CacheObject, ID: 2, Generation: 1}
	cache, err := bulk.OpenObject(ctx, name, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	if err = bulk.Sync(ctx); err == nil {
		t.Fatal("Bulk получил общий State barrier")
	}
	if err = bulk.RemoveCache(ctx, name); err == nil {
		t.Fatal("удалён открытый cache owner")
	}
	if err = bulk.RemoveCache(ctx, rootName); err == nil {
		t.Fatal("удалён recovery root")
	}
	if err = cache.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = bulk.SyncCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err = bulk.RemoveCache(ctx, name); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 8)
	if n, err := root.ReadAt(ctx, buffer, 0); err != nil || n != 8 || string(buffer) != "critical" {
		t.Fatal("root повреждён", err)
	}
	if err = root.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = bulk.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = state.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
