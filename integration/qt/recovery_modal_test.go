//go:build integration

package qtprobe

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestWALFlusherContinuesDuringModalDialog(t *testing.T) {
	workerPath := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(workerPath) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	base, err := os.MkdirTemp("", "uniedit-modal-")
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
	ctx := worker.WithOperationID(parent, 800)
	directory, err := pool.OpenStateRoot(ctx, filepath.Join(base, "profile"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	file, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.WALObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	ref := func(id uint64) document.PageRef {
		return document.PageRef{ID: id, Checksum: sha256.Sum256([]byte{byte(id)})}
	}
	wal, err := session.CreateWAL(ctx, file, session.WALBase{DocumentID: 1, Generation: 1, Sequence: 1, Revision: 1, Root: ref(1), History: ref(2)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = wal.Append(ctx, session.WALRecord{Sequence: 2, Revision: 2, BeforeRoot: ref(1), AfterRoot: ref(3), History: ref(4)}, nil); err != nil {
		t.Fatal(err)
	}
	if !startModal(5100) {
		t.Fatal("диалог не поставлен в Qt очередь")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !modalActive() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !modalActive() {
		t.Fatal("модальный диалог не открыт")
	}
	started := time.Now()
	flusherCtx, stopFlusher := context.WithCancel(ctx)
	flusherDone := make(chan struct{})
	var flusherError error
	go func() { flusherError = session.RunFlusher(flusherCtx, wal, nil); close(flusherDone) }()
	t.Cleanup(func() {
		stopFlusher()
		select {
		case <-flusherDone:
			if flusherError != nil {
				t.Error(flusherError)
			}
		case <-time.After(time.Second):
			t.Error("flusher не завершён; owner остаётся у pool")
		}
	})
	deadline = time.Now().Add(3500 * time.Millisecond)
	for wal.Snapshot().DurableSequence != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if wal.Snapshot().DurableSequence != 2 || !modalActive() {
		t.Fatal("WAL зависел от завершения модального диалога", wal.Snapshot())
	}
	durableAfter := time.Since(started)
	deadline = time.Now().Add(6 * time.Second)
	for modalActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	duration := time.Since(started)
	if modalActive() || duration < 5*time.Second {
		t.Fatal("диалог не был открыт >5 с", duration)
	}
	status := session.ObserveProtection(wal.Snapshot(), time.Now())
	if status.Recovery != document.Protected || status.BlockInput {
		t.Fatal(status)
	}
	encoded, err := json.Marshal(map[string]any{"headless": true, "native_input_validated": false, "modal_ms": float64(duration) / float64(time.Millisecond), "durable_after_ms": float64(durableAfter) / float64(time.Millisecond), "durable_during_modal": true})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UNIEDIT_MODAL_WAL_METRICS=%s", encoded)
	stopFlusher()
	select {
	case <-flusherDone:
		if flusherError != nil {
			t.Fatal(flusherError)
		}
	case <-time.After(time.Second):
		t.Fatal("flusher не завершён до Close")
	}
	if err = file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = directory.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
