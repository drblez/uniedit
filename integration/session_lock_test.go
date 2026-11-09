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

// TestSessionLockIsOwnedByWorker проверяет реальный отказ второго экземпляра и
// повторное получение после подтверждённого Close, без stale lock по наличию имени.
func TestSessionLockIsOwnedByWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctx = worker.WithOperationID(ctx, 700)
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
	dir, err := pool.OpenStateRoot(ctx, filepath.Join(t.TempDir(), "lock"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	name := platform.ObjectName{Kind: platform.ManifestObject, ID: 1, Generation: 1}
	first, err := dir.OpenObject(ctx, name, platform.OpenOrCreate)
	if err != nil {
		t.Fatal(err)
	}
	if err = first.LockSession(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := dir.OpenObject(ctx, name, platform.OpenOrCreate)
	if err != nil {
		t.Fatal(err)
	}
	if err = second.LockSession(ctx); err == nil {
		t.Fatal("второй владелец получил lock")
	}
	if err = first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = second.LockSession(ctx); err != nil {
		t.Fatal(err)
	}
	if err = second.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = dir.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
