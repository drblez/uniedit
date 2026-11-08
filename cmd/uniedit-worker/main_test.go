package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestFileWorkerPerformsRealIOAndStreamsViewport(t *testing.T) {
	client, child := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	service := platform.NewIOService(platform.ServicePolicy{StateWriter: true})
	server, err := worker.NewServer(worker.StateRole, &fileHandler{service: service, saves: &worker.SaveService{Role: worker.StateRole, IO: service}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Run(context.Background(), child, child) }()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("worker не остановлен")
		}
	})
	if hello, err := worker.ReadFrame(client); err != nil || hello.Header.Kind != worker.HelloMessage {
		t.Fatal(hello, err)
	}
	sequence := uint64(0)
	run := func(header worker.Header, payload []byte) (worker.Frame, []worker.Frame) {
		t.Helper()
		sequence++
		header.Role = worker.StateRole
		header.OperationID = 1
		header.RequestID = sequence
		if header.Kind == "" {
			header.Kind = worker.StartMessage
		}
		if err := worker.WriteFrame(client, worker.Frame{Header: header, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		var parts []worker.Frame
		tracker, err := worker.NewReplyTracker(header)
		if err != nil {
			t.Fatal(err)
		}
		for {
			frame, err := worker.ReadFrame(client)
			if err != nil {
				t.Fatal(err)
			}
			if err = tracker.Accept(frame.Header); err != nil {
				t.Fatal(err)
			}
			switch frame.Header.Kind {
			case worker.BeginIOMessage:
				permit := frame.Header
				permit.Kind = worker.PermitIOMessage
				if err = tracker.Permit(permit.StepID); err != nil {
					t.Fatal(err)
				}
				if err = worker.WriteFrame(client, worker.Frame{Header: permit}); err != nil {
					t.Fatal(err)
				}
			case worker.ViewportMessage:
				parts = append(parts, frame)
			case worker.FailedMessage:
				t.Fatal("реальный I/O завершился ошибкой", frame.Header)
			case worker.CompletedMessage:
				return frame, parts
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
	root, _ := run(worker.Header{Command: string(platform.OpenRootCommand)}, payload)
	payload, err = json.Marshal(platform.OpenObjectArgs{Name: platform.ObjectName{Kind: platform.BaseObject, ID: 1, Generation: 1}, Mode: platform.CreateNew})
	if err != nil {
		t.Fatal(err)
	}
	file, _ := run(worker.Header{Command: string(platform.OpenObjectCommand), Handle: root.Header.Handle}, payload)
	text := []byte("A\r\nя🙂\rB\nC")
	run(worker.Header{Command: string(platform.WriteAtCommand), Handle: file.Header.Handle}, text)
	run(worker.Header{Command: string(platform.SyncCommand), Handle: file.Header.Handle}, nil)
	read, _ := run(worker.Header{Command: string(platform.ReadAtCommand), Handle: file.Header.Handle, ReadBytes: uint32(len(text) + 2)}, nil)
	if !read.Header.EOF || !bytes.Equal(read.Payload, text) {
		t.Fatal("бинарное чтение изменило байты", read.Header)
	}
	request := view.ViewportRequest{DocumentID: 1, RootID: 7, Revision: 2, WindowGeneration: 3, Start: document.DocPosition{RootID: 7, PieceID: 1}, PageBytes: 4096, FragmentBytes: 64 << 10}
	payload, err = json.Marshal(viewportArgs{Request: request, Raw: view.RawProjection{PieceID: 1, Length: uint64(len(text)), Encoding: document.UTF8, OriginalLine: view.LineReference{Number: document.Count{Known: true, Value: 17}, Start: request.Start}}})
	if err != nil {
		t.Fatal(err)
	}
	_, parts := run(worker.Header{Kind: worker.ReadViewportMessage, DocumentID: 1, RootID: 7, ExpectedRevision: 2, WindowGeneration: 3, Handle: file.Header.Handle}, payload)
	var projected []byte
	for _, part := range parts {
		var decoded struct {
			Index    int
			Fragment view.Fragment
			Segment  document.WindowSegment
		}
		if err = json.Unmarshal(part.Payload, &decoded); err != nil {
			t.Fatal(err)
		}
		projected = append(projected, decoded.Fragment.Text...)
	}
	if !bytes.Equal(projected, text) {
		t.Fatal("проекция изменила текст", string(projected))
	}
	run(worker.Header{Command: string(platform.CloseFileCommand), Handle: file.Header.Handle}, nil)
	run(worker.Header{Command: string(platform.CloseDirectoryCommand), Handle: root.Header.Handle}, nil)
}
