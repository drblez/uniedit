package qt

import (
	"context"
	"errors"
	"testing"
)

type submitFunc func(Request) error

func (f submitFunc) Submit(r Request) error { return f(r) }
func TestClientBoundsPendingAndRoutesOutOfOrderACK(t *testing.T) {
	var requests []Request
	client := NewClient(submitFunc(func(r Request) error { requests = append(requests, r); return nil }))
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
	}))
	event, err := client.Call(ctx, Request{Kind: CreateBrowseCommand}, nil)
	if !errors.Is(err, context.Canceled) || event.View != 77 || client.Pending() != 0 {
		t.Fatal(event, err)
	}
}
func TestClientKnownSubmitRejectionDoesNotLeakPending(t *testing.T) {
	client := NewClient(submitFunc(func(Request) error { return &Error{Status: Busy} }))
	if _, err := client.Start(Request{Kind: BarrierCommand}, nil); !IsStatus(err, Busy) || client.Pending() != 0 {
		t.Fatal(err)
	}
}

// TestClientAbandonedACKFreesOwnedPayload проверяет оба порядка гонки timeout/ACK
// без настоящего ожидания трёх секунд; повторного владельца native payload нет.
func TestClientAbandonedACKFreesOwnedPayload(t *testing.T) {
	for _, beforeDelivery := range []bool{true, false} {
		client := NewClient(submitFunc(func(Request) error { return nil }))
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
