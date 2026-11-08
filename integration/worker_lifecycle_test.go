//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestSeparateWorkerOwnsIOAndWaitConfirmsShutdown(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER, проверка не считается запущенной")
	}
	factory, err := worker.ExecFactory(executable, worker.StateRole)
	if err != nil {
		t.Fatal(err)
	}
	supervisor, err := worker.NewSupervisor(worker.StateRole, factory, worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.Cleanup(func() {
		supervisor.Stop()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cleanupCancel()
		if err := supervisor.Wait(cleanupCtx); err != nil {
			t.Error(err)
		}
	})
	requestID := uint64(0)
	call := func(command platform.Command, handle uint64, payload []byte, readBytes uint32) worker.Frame {
		t.Helper()
		requestID++
		future, err := supervisor.Submit(ctx, worker.Frame{Header: worker.Header{Kind: worker.StartMessage, Role: worker.StateRole, OperationID: 1, RequestID: requestID, Command: string(command), Handle: handle, ReadBytes: readBytes}, Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case _, ok := <-future.Events():
				if !ok {
					result := <-future.Result()
					if result.Err != nil {
						t.Fatal(result.Err, result.IO)
					}
					return result.Frame
				}
			case result := <-future.Result():
				if result.Err != nil {
					t.Fatal(result.Err, result.IO)
				}
				return result.Frame
			}
		}
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(platform.OpenRootArgs{Path: filepath.Join(base, "state")})
	if err != nil {
		t.Fatal(err)
	}
	root := call(platform.OpenRootCommand, 0, payload, 0)
	payload, err = json.Marshal(platform.OpenObjectArgs{Name: platform.ObjectName{Kind: platform.WALObject, ID: 1, Generation: 1}, Mode: platform.CreateNew})
	if err != nil {
		t.Fatal(err)
	}
	file := call(platform.OpenObjectCommand, root.Header.Handle, payload, 0)
	text := []byte("отдельный процесс\r\nWAL")
	call(platform.WriteAtCommand, file.Header.Handle, text, 0)
	call(platform.SyncCommand, file.Header.Handle, nil, 0)
	read := call(platform.ReadAtCommand, file.Header.Handle, nil, uint32(len(text)))
	if !bytes.Equal(read.Payload, text) {
		t.Fatal("текст изменён")
	}
	call(platform.CloseFileCommand, file.Header.Handle, nil, 0)
	call(platform.CloseDirectoryCommand, root.Header.Handle, nil, 0)
	if snapshot := supervisor.Snapshot(); snapshot.PID == 0 || snapshot.PID == os.Getpid() || !snapshot.Alive {
		t.Fatal("нет отдельного процесса", snapshot)
	}
	supervisor.Stop()
	if err = supervisor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if snapshot := supervisor.Snapshot(); snapshot.Alive || !snapshot.WaitConfirmed {
		t.Fatal("ложная остановка", snapshot)
	}
}

func TestFourWorkersReportMeasuredTreeMemory(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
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
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		ready := true
		seen := map[int]bool{}
		for _, snapshot := range pool.Snapshots() {
			if !snapshot.Ready || snapshot.PID == 0 {
				ready = false
			}
			if snapshot.PID != 0 {
				if seen[snapshot.PID] {
					t.Fatal("повтор PID")
				}
				seen[snapshot.PID] = true
			}
		}
		if ready {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("четыре роли не готовы", pool.Snapshots())
		case <-time.After(5 * time.Millisecond):
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ticket, err := pool.RequestMemory(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var result worker.CallResult
	select {
	case result = <-ticket.Future.Result():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if result.Err != nil {
		t.Fatal(result.Err, result.IO)
	}
	governor, err := worker.NewMemoryGovernor(worker.DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	if err = governor.AcceptMeasurement(result, time.Now()); err != nil {
		t.Fatal("измерение не пригодно для admission", err)
	}
	var memory platform.MemoryInfo
	if err = json.Unmarshal(result.Frame.Payload, &memory); err != nil {
		t.Fatal(err)
	}
	if memory.ProcessCount != 5 || memory.RSSBytes == 0 || memory.AvailableBytes > memory.PhysicalBytes {
		t.Fatal(memory)
	}
	t.Logf("RSS parent+4 workers=%d; available=%d; measurement=%s", memory.RSSBytes, memory.AvailableBytes, memory.ObservedAt.Sub(memory.StartedAt))
}
