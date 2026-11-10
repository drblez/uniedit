//go:build windows

package platform

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

// TestNativeExportTargetPublishSyncAndDiscardOwn проходит полный цикл экспорта на
// Windows: SyncPublished сбрасывает буферы опубликованного файла, DiscardOwn удаляет
// только собственные temp и transaction, а destination сохраняет байты.
func TestNativeExportTargetPublishSyncAndDiscardOwn(t *testing.T) {
	destination := filepath.Join(t.TempDir(), "output.txt")
	gate := &windowsSaveGate{}
	ctx := context.Background()
	target, err := OpenNativeExportTarget(ctx, gate, destination, 71, nil, false)
	if target != nil {
		defer func() {
			if err := target.Close(ctx); err != nil {
				t.Error(err)
			}
			if len(gate.live) != 0 {
				t.Error("утечка native handles", len(gate.live))
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	point, err := target.Objects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("first\nsecond🙂\n")
	if n, err := target.WriteAt(ctx, data, 0); err != nil || n != len(data) {
		t.Fatal(n, err)
	}
	if err = target.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	point.Bytes = uint64(len(data))
	point.SHA256 = sha256.Sum256(data)
	if err = target.CloseTemp(ctx); err != nil {
		t.Fatal(err)
	}
	if status, err := target.Publish(ctx, point); err != nil || status != SavePublished {
		t.Fatal(status, err)
	}
	if err = target.SyncPublished(ctx); err != nil {
		t.Fatal("SyncPublished", err)
	}
	if err = target.DiscardOwn(ctx, point); err != nil {
		t.Fatal("DiscardOwn", err)
	}
	raw, err := os.ReadFile(destination)
	if err != nil || string(raw) != string(data) {
		t.Fatal("destination", err)
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(destination), ".uniedit-export-0000000000000047")); !os.IsNotExist(err) {
		t.Fatal("transaction не удалён", err)
	}
}
