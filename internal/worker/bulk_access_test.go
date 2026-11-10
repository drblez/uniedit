package worker

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

// TestBulkPriorityAndCancelledWait проверяет одиночное владение, запрос уступки,
// отказ фона и снятие foreground ожидания при отмене без новой горутины worker.
func TestBulkPriorityAndCancelledWait(t *testing.T) {
	p := &Pool{bulkAccess: make(chan struct{}, 1)}
	p.bulkAccess <- struct{}{}
	low, err := p.AcquireBulk(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		release, err := p.AcquireBulk(ctx, true)
		if release != nil {
			release()
		}
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for !p.BulkRequested() {
		if time.Now().After(deadline) {
			t.Fatal("foreground не зарегистрирован")
		}
		runtime.Gosched()
	}
	if _, err := p.AcquireBulk(t.Context(), false); !errors.Is(err, ErrBulkYield) {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if p.BulkRequested() {
		t.Fatal("отменённое ожидание осталось")
	}
	low()
	low()
	high, err := p.AcquireBulk(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	high()
}
