package qt

import (
	"context"
	"errors"
	"testing"
	"time"
)

type submitFunc func(Request) error

func (f submitFunc) Submit(r Request) error { return f(r) }
func TestClientBoundsPendingAndRoutesOutOfOrderACK(t *testing.T) {
	var requests []Request
	client := NewClient(submitFunc(func(r Request) error { requests = append(requests, r); return nil }), nil)
	receipts := make([]Receipt, QueueCapacity)
	for i := range receipts {
		var err error
		receipts[i], err = client.Start(Request{Kind: BarrierCommand}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.Start(Request{Kind: BarrierCommand}, nil); !IsStatus(err, Busy) {
		t.Fatal(err)
	}
	for i := len(requests) - 1; i >= 0; i-- {
		event := Event{Kind: Acknowledged, RequestID: requests[i].ID, Arg0: uint64(i)}
		if !client.Deliver(event) {
			t.Fatal("ACK потерян")
		}
		if got := <-receipts[i].reply; got != event {
			t.Fatal(got)
		}
	}
	if client.Pending() != 0 || client.Deliver(Event{Kind: Acknowledged, RequestID: 1}) {
		t.Fatal("повторный ACK")
	}
}
func TestClientKeepsCreatedHandleAfterCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var client *Client
	client = NewClient(submitFunc(func(r Request) error {
		cancel()
		client.Deliver(Event{Kind: Acknowledged, RequestID: r.ID, View: 77})
		return nil
	}), nil)
	event, err := client.Call(ctx, Request{Kind: CreateBrowseCommand}, nil)
	if !errors.Is(err, context.Canceled) || event.View != 77 || client.Pending() != 0 {
		t.Fatal(event, err)
	}
}

// TestClientWaitsForLateACKUntilStop проверяет, что Call ждёт ACK без срока по
// часам и после отмены ctx, а прекращает ожидание только закрытием stop.
func TestClientWaitsForLateACKUntilStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var client *Client
	late := make(chan uint64, 1)
	client = NewClient(submitFunc(func(r Request) error {
		cancel()
		late <- r.ID
		return nil
	}), nil)
	go func() {
		id := <-late
		time.Sleep(100 * time.Millisecond)
		client.Deliver(Event{Kind: Acknowledged, RequestID: id, View: 78})
	}()
	event, err := client.Call(ctx, Request{Kind: CreateBrowseCommand}, nil)
	if !errors.Is(err, context.Canceled) || event.View != 78 || client.Pending() != 0 {
		t.Fatal(event, err)
	}
	stop := make(chan struct{})
	client = NewClient(submitFunc(func(Request) error { close(stop); return nil }), stop)
	_, err = client.Call(t.Context(), Request{Kind: CreateBrowseCommand}, nil)
	var abandoned *CallTimeoutError
	if !errors.As(err, &abandoned) || abandoned.Command != CreateBrowseCommand || client.Pending() != 1 {
		t.Fatal(err, client.Pending())
	}
}
func TestClientKnownSubmitRejectionDoesNotLeakPending(t *testing.T) {
	client := NewClient(submitFunc(func(Request) error { return &Error{Status: Busy} }), nil)
	if _, err := client.Start(Request{Kind: BarrierCommand}, nil); !IsStatus(err, Busy) || client.Pending() != 0 {
		t.Fatal(err)
	}
}

// TestClientAbandonedACKFreesOwnedPayload проверяет оба порядка гонки прекращения
// ожидания и ACK; повторного владельца native payload нет.
func TestClientAbandonedACKFreesOwnedPayload(t *testing.T) {
	for _, beforeDelivery := range []bool{true, false} {
		client := NewClient(submitFunc(func(Request) error { return nil }), nil)
		receipt, err := client.Start(Request{Kind: CaptureViewCommand}, nil)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := NewPayload([]byte("owned"))
		if err != nil {
			t.Fatal(err)
		}
		if beforeDelivery {
			client.abandon(receipt)
		}
		if !client.Deliver(Event{Kind: Acknowledged, RequestID: receipt.ID, Payload: payload}) {
			t.Fatal("ACK lost")
		}
		if !beforeDelivery {
			client.abandon(receipt)
		}
		if client.Pending() != 0 {
			t.Fatal("pending leak")
		}
		if err = FreePayload(payload); !IsStatus(err, StaleHandle) {
			t.Fatal("payload leak", err)
		}
	}
}

// TestClientRetainsAcceptedACKAfterPayloadCleanupFailure моделирует отказ
// cleanup уже принятого Submit реальным stale native payload handle. ACK view
// и его owned payload должны дойти до caller вместе с ошибкой, без retry/утечки.
func TestClientRetainsAcceptedACKAfterPayloadCleanupFailure(t *testing.T) {
	var client *Client
	calls := 0
	var ackPayload Handle
	client = NewClient(submitFunc(func(request Request) error {
		calls++
		// Fake transport принял запрос и завершил жизнь исходной копии раньше
		// обычного deferred cleanup, что даёт проверяемый FreePayload отказ.
		if err := FreePayload(request.Payload); err != nil {
			t.Fatal(err)
		}
		var err error
		ackPayload, err = NewPayload([]byte("ack-owned"))
		if err != nil {
			t.Fatal(err)
		}
		if !client.Deliver(Event{Kind: Acknowledged, RequestID: request.ID, View: 77, Payload: ackPayload}) {
			t.Fatal("ACK")
		}
		return nil
	}), nil)
	event, err := client.Call(t.Context(), Request{Kind: CreateEditorCommand}, []byte("request"))
	if calls != 1 || event.View != 77 || event.Payload != ackPayload || !IsStatus(err, StaleHandle) || client.Pending() != 0 {
		t.Fatal(calls, event, err, client.Pending())
	}
	data, readErr := ReadPayload(event.Payload, 0, 32)
	if readErr != nil || string(data) != "ack-owned" {
		t.Fatal(readErr, string(data))
	}
	if err := FreePayload(event.Payload); err != nil {
		t.Fatal(err)
	}
	if err := FreePayload(event.Payload); !IsStatus(err, StaleHandle) {
		t.Fatal("не подтверждено освобождение", err)
	}
}
