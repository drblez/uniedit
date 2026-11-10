//go:build integration && linux

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestRemoteExportTargetSurvivesRealOwnerExit проверяет production Bulk port,
// настоящий Stop/Wait/inspection/restart, неизменность prefix и no-clobber publication.
func TestRemoteExportTargetSurvivesRealOwnerExit(t *testing.T) {
	f := newRemoteMatchFixture(t)
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "remote-export-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	destination := filepath.Join(base, "output.txt")
	const exportID = 901
	target, err := f.pool.OpenExportTarget(f.ctx, destination, exportID, nil, false)
	if target != nil {
		defer target.Close(f.ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	point, err := target.Objects(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = target.WriteAt(f.ctx, []byte("first\ndraft tail"), 0); err != nil {
		t.Fatal(err)
	}
	if err = target.Sync(f.ctx); err != nil {
		t.Fatal(err)
	}
	point.Bytes = 6
	point.SHA256 = sha256.Sum256([]byte("first\n"))
	old := target
	generation, err := f.pool.SlotGeneration(1)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.pool.StopWorker(1, generation); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err = f.pool.WaitWorker(wait, 1, generation); err != nil {
		t.Fatal(err)
	}
	// Настоящее обследование после Wait, до разрешения нового physical owner.
	tempPath := filepath.Join(base, fmt.Sprintf(".uniedit-export-%016x", exportID), "output.tmp")
	identity, size, err := testFileIdentity(tempPath)
	if err != nil || identity != point.Temp || size < point.Bytes {
		t.Fatal(identity, size, err)
	}
	bytes, err := os.ReadFile(tempPath)
	if err != nil || sha256.Sum256(bytes[:point.Bytes]) != point.SHA256 {
		t.Fatal("prefix changed", err)
	}
	if err = f.pool.ConfirmInspection(1, generation); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.RestartSlot(1, generation, os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy()); err != nil {
		t.Fatal(err)
	}
	ctx := worker.WithOperationID(t.Context(), 2)
	for deadline := time.Now().Add(2 * time.Second); !f.pool.Snapshots()[0].Ready; {
		if time.Now().After(deadline) {
			t.Fatal("Bulk not ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err = old.Objects(f.ctx); err == nil {
		t.Fatal("old generation accepted")
	}
	target, err = f.pool.OpenExportTarget(ctx, destination, exportID, &point, false)
	if target != nil {
		defer target.Close(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	read := make([]byte, 6)
	if n, err := target.ReadAt(ctx, read, 0); err != nil || n != len(read) || string(read) != "first\n" {
		t.Fatal(n, read, err)
	}
	if err = target.Shrink(ctx, 6); err != nil {
		t.Fatal(err)
	}
	if _, err = target.WriteAt(ctx, []byte("second🙂\n"), 6); err != nil {
		t.Fatal(err)
	}
	if err = target.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	full := []byte("first\nsecond🙂\n")
	point.Bytes = uint64(len(full))
	point.SHA256 = sha256.Sum256(full)
	if err = target.CloseTemp(ctx); err != nil {
		t.Fatal(err)
	}
	if status, err := target.Publish(ctx, point); err != nil || status != platform.SavePublished {
		t.Fatal(status, err)
	}
	if err = target.SyncPublished(ctx); err != nil {
		t.Fatal(err)
	}
	if err = target.DiscardOwn(ctx, point); err != nil {
		t.Fatal(err)
	}
	if err = target.Close(ctx); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(destination)
	if err != nil || string(actual) != string(full) {
		t.Fatal(actual, err)
	}
	// После удаления private участников Published resume всё ещё освобождает pin.
	target, err = f.pool.OpenExportTarget(ctx, destination, exportID, &point, true)
	if target != nil {
		defer target.Close(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	if published, err := target.Published(ctx, point); err != nil || !published {
		t.Fatal(published, err)
	}
	if err = target.SyncPublished(ctx); err != nil {
		t.Fatal(err)
	}
	if err = target.DiscardOwn(ctx, point); err != nil {
		t.Fatal(err)
	}
}

// TestRemoteExportNoClobberRejectsExistingDestination проверяет настоящий wire
// код Conflict и сохранение существующего файла при публикации другого temp.
func TestRemoteExportNoClobberRejectsExistingDestination(t *testing.T) {
	f := newRemoteMatchFixture(t)
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "remote-export-existing-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	destination := filepath.Join(base, "keep.txt")
	if err = os.WriteFile(destination, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	target, err := f.pool.OpenExportTarget(f.ctx, destination, 902, nil, false)
	if target != nil {
		defer target.Close(f.ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	point, err := target.Objects(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	point.Bytes = 3
	point.SHA256 = sha256.Sum256([]byte("own"))
	if _, err = target.WriteAt(f.ctx, []byte("own"), 0); err != nil {
		t.Fatal(err)
	}
	if err = target.Sync(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = target.CloseTemp(f.ctx); err != nil {
		t.Fatal(err)
	}
	if status, err := target.Publish(f.ctx, point); status == platform.SavePublished || !errors.Is(err, platform.ErrExportTargetConflict) {
		t.Fatal(status, err)
	}
	actual, err := os.ReadFile(destination)
	if err != nil || string(actual) != "foreign" {
		t.Fatal(actual, err)
	}
}
