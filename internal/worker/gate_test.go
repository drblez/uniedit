package worker

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"testing"
)

type senderFunc func(Frame) error

func (f senderFunc) Send(frame Frame) error { return f(frame) }
func TestComputeUsesSeparatePermitAndDoesNotConsumeFileSlot(t *testing.T) {
	var gate *WireGate
	var events []MessageKind
	var err error
	gate, err = NewWireGate(senderFunc(func(frame Frame) error {
		events = append(events, frame.Header.Kind)
		if frame.Header.Kind == BeginComputeMessage {
			permit := frame.Header
			permit.Kind = PermitComputeMessage
			return gate.permit(permit)
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := Header{Kind: StartMessage, Role: BulkRole, OperationID: 1, RequestID: 2}
	ctx, err := gate.bind(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	if err = gate.RunRegexp(ctx, func() error { called = true; return nil }); err != nil || !called || gate.FileCount() != 0 {
		t.Fatal(called, err)
	}
	if len(events) != 2 || events[0] != BeginComputeMessage || events[1] != EndComputeMessage {
		t.Fatal(events)
	}
}
func TestFileCreditsAreBoundedAndOldRequestCannotIssueIO(t *testing.T) {
	gate, _ := NewWireGate(senderFunc(func(Frame) error { return nil }))
	request := Header{Kind: StartMessage, Role: StateRole, OperationID: 1, RequestID: 2}
	ctx, err := gate.bind(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var first uint64
	for i := 0; i < 16; i++ {
		id, err := gate.AcquireFile(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = id
		}
	}
	if _, err = gate.AcquireFile(ctx); !errors.Is(err, ErrBusy) {
		t.Fatal("17-й дескриптор разрешён", err)
	}
	gate.unbind()
	request.RequestID++
	nextCtx, err := gate.bind(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err = gate.Do(ctx, platform.IOCall{Kind: platform.ReadCall, Handle: first}, func() error { t.Fatal("старый request вошёл в I/O"); return nil }); !errors.Is(err, ErrLateReply) {
		t.Fatal(err)
	}
	gate.ReleaseFile(first)
	if _, err = gate.AcquireFile(nextCtx); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationAndDurabilityAreFactsFromPermittedCalls(t *testing.T) {
	var gate *WireGate
	var frames []Frame
	gate, _ = NewWireGate(senderFunc(func(frame Frame) error {
		frames = append(frames, frame)
		if frame.Header.Kind == BeginIOMessage {
			permit := frame.Header
			permit.Kind = PermitIOMessage
			return gate.permit(permit)
		}
		return nil
	}))
	ctx, err := gate.bind(context.Background(), Header{Kind: StartMessage, Role: StateRole, OperationID: 1, RequestID: 1})
	if err != nil {
		t.Fatal(err)
	}
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = gate.Do(ctx, platform.IOCall{Kind: platform.RenameCall, Handle: token, Publishing: true}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = gate.Do(ctx, platform.IOCall{Kind: platform.SyncCall, Handle: token, ConfirmsDurability: true}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(frames) != 4 || !frames[0].Header.Publishing || frames[0].Header.Published || !frames[1].Header.Published || !frames[3].Header.Durable {
		t.Fatal(frames)
	}
}
