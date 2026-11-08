package worker

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/platform"
)

type reportedFailure struct {
	code  string
	trace diagnostics.Trace
}

func (e reportedFailure) Error() string                      { return "private text must not escape" }
func (e reportedFailure) WorkerErrorCode() string            { return e.code }
func (e reportedFailure) DiagnosticTrace() diagnostics.Trace { return e.trace }
func TestHandlerErrorCodeIsClosedAndTraceIsSafe(t *testing.T) {
	for _, code := range []string{"NoMemory", "StaleSource", "Incomplete", "arbitrary private code"} {
		t.Run(code, func(t *testing.T) {
			client, _ := testServer(t, handlerFunc(func(context.Context, Frame, platform.IOGate, *JobOutput) (Frame, error) {
				return Frame{}, reportedFailure{code: code, trace: diagnostics.CaptureTrace(0)}
			}))
			frame := runRequest(t, client, requestFor(1))
			want := code
			if !validWorkerCode(want) {
				want = "InternalFailure"
			}
			if frame.Header.Kind != FailedMessage || frame.Header.Code != want || bytes.Contains(frame.Payload, []byte("private")) {
				t.Fatal(frame)
			}
			if want == "InternalFailure" && len(frame.Payload) == 0 {
				t.Fatal("стек исключения потерян")
			}
		})
	}
}

type handlerFunc func(context.Context, Frame, platform.IOGate, *JobOutput) (Frame, error)

func (h handlerFunc) Handle(ctx context.Context, f Frame, g platform.IOGate, o *JobOutput) (Frame, error) {
	return h(ctx, f, g, o)
}

func testServer(t *testing.T, handler Handler) (net.Conn, <-chan error) {
	t.Helper()
	client, child := net.Pipe()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(StateRole, handler)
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
		case <-done:
		case <-time.After(time.Second):
			t.Error("сервер не остановлен")
		}
	})
	hello, err := ReadFrame(client)
	if err != nil || hello.Header.Kind != HelloMessage {
		t.Fatal(hello, err)
	}
	return client, done
}

func requestFor(id uint64) Header {
	return Header{Kind: StartMessage, Role: StateRole, OperationID: 1, RequestID: id}
}
func runRequest(t *testing.T, client net.Conn, request Header) Frame {
	t.Helper()
	if err := WriteFrame(client, Frame{Header: request}); err != nil {
		t.Fatal(err)
	}
	tracker, err := NewReplyTracker(request)
	if err != nil {
		t.Fatal(err)
	}
	for {
		frame, err := ReadFrame(client)
		if err != nil {
			t.Fatal(err)
		}
		if err = tracker.Accept(frame.Header); err != nil {
			t.Fatal(err)
		}
		if frame.Header.Kind == BeginIOMessage {
			permit := frame.Header
			permit.Kind = PermitIOMessage
			if err = tracker.Permit(permit.StepID); err != nil {
				t.Fatal(err)
			}
			if err = WriteFrame(client, Frame{Header: permit}); err != nil {
				t.Fatal(err)
			}
		}
		if frame.Header.Kind == CompletedMessage || frame.Header.Kind == FailedMessage {
			return frame
		}
	}
}

func TestServerRebindsExistingFileToEachNewRequest(t *testing.T) {
	var token uint64
	var saved platform.IOGate
	var calls atomic.Int32
	handler := handlerFunc(func(ctx context.Context, request Frame, gate platform.IOGate, _ *JobOutput) (Frame, error) {
		if request.Header.RequestID == 1 {
			var err error
			token, err = gate.AcquireFile(ctx)
			if err != nil {
				return Frame{}, err
			}
			saved = gate
			return Frame{}, gate.Do(ctx, platform.IOCall{Kind: platform.OpenCall, Handle: token}, func() error { calls.Add(1); return nil })
		}
		err := saved.Do(ctx, platform.IOCall{Kind: platform.CloseCall, Handle: token}, func() error { calls.Add(1); return nil })
		if err == nil {
			saved.ReleaseFile(token)
		}
		return Frame{}, err
	})
	client, _ := testServer(t, handler)
	for id := uint64(1); id <= 2; id++ {
		frame := runRequest(t, client, requestFor(id))
		if frame.Header.Kind != CompletedMessage {
			t.Fatal(frame)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("не выполнены реальные разрешённые actions")
	}
}

func TestCancelBeforePermitNeverEntersAction(t *testing.T) {
	var entered atomic.Bool
	handlerDone := make(chan struct{})
	client, _ := testServer(t, handlerFunc(func(ctx context.Context, _ Frame, gate platform.IOGate, _ *JobOutput) (Frame, error) {
		defer close(handlerDone)
		token, err := gate.AcquireFile(ctx)
		if err != nil {
			return Frame{}, err
		}
		return Frame{}, gate.Do(ctx, platform.IOCall{Kind: platform.WriteCall, Handle: token, Bytes: 4}, func() error { entered.Store(true); return nil })
	}))
	request := requestFor(1)
	if err := WriteFrame(client, Frame{Header: request}); err != nil {
		t.Fatal(err)
	}
	begin, err := ReadFrame(client)
	if err == nil && begin.Header.Kind == AcceptedMessage {
		begin, err = ReadFrame(client)
	}
	if err != nil || begin.Header.Kind != BeginIOMessage {
		t.Fatal(begin, err)
	}
	cancel := request
	cancel.Kind = CancelMessage
	if err = WriteFrame(client, Frame{Header: cancel}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Fatal("отмена не дошла до gate")
	}
	if entered.Load() {
		t.Fatal("действие выполнено без разрешения")
	}
}

func TestServerDoesNotExposeRawFailure(t *testing.T) {
	client, _ := testServer(t, handlerFunc(func(context.Context, Frame, platform.IOGate, *JobOutput) (Frame, error) {
		return Frame{}, errors.New("secret source text /home/person/path")
	}))
	frame := runRequest(t, client, requestFor(1))
	if frame.Header.Kind != FailedMessage || frame.Header.Code != "IOFailure" || len(frame.Payload) != 0 {
		t.Fatal("небезопасная ошибка", frame)
	}
}
