package session

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

type protectionProbe struct {
	mu      sync.Mutex
	status  WALStatus
	started chan struct{}
	permit  chan struct{}
	fail    bool
	calls   int
}

func (p *protectionProbe) Snapshot() WALStatus { p.mu.Lock(); defer p.mu.Unlock(); return p.status }
func (p *protectionProbe) Sync(ctx context.Context) error {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	p.started <- struct{}{}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.permit:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		p.status.Failed = true
		return io.ErrClosedPipe
	}
	p.status.DurableSequence = p.status.CommittedSequence
	return nil
}

// TestProtectionLagNeverBlocksInputDuringBlockedSync проверяет, что отставание
// Sync любой длительности остаётся Lagging и не ограничивает ввод.
func TestProtectionLagNeverBlocksInputDuringBlockedSync(t *testing.T) {
	start := time.Unix(100, 0)
	probe := &protectionProbe{status: WALStatus{CommittedSequence: 2, DurableSequence: 1, PendingSince: start}, started: make(chan struct{}, 1), permit: make(chan struct{})}
	ticks := make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunFlusher(ctx, probe, ticks) }()
	ticks <- start.Add(time.Second)
	select {
	case <-probe.started:
	case <-time.After(time.Second):
		t.Fatal("Sync не начат")
	}
	for _, test := range []struct {
		age   time.Duration
		state document.RecoveryState
		block bool
	}{{3 * time.Second, document.Lagging, false}, {4 * time.Second, document.Lagging, false}, {time.Hour, document.Lagging, false}} {
		status := ObserveProtection(probe.Snapshot(), start.Add(test.age))
		if status.Recovery != test.state || status.BlockInput != test.block || status.DurableSequence != 1 {
			t.Fatal(status)
		}
	}
	// Подтверждённый Sync возвращает Protected, не повторяя транзакцию.
	close(probe.permit)
	deadline := time.Now().Add(time.Second)
	for probe.Snapshot().DurableSequence != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if status := ObserveProtection(probe.Snapshot(), start.Add(6*time.Second)); status.Recovery != document.Protected || status.BlockInput {
		t.Fatal(status)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("flusher не завершился")
	}
}
func TestProtectionSyncFailureDoesNotRetryOrReportDurability(t *testing.T) {
	probe := &protectionProbe{status: WALStatus{CommittedSequence: 2, DurableSequence: 1}, started: make(chan struct{}, 1), permit: make(chan struct{}), fail: true}
	close(probe.permit)
	ticks := make(chan time.Time, 1)
	ticks <- time.Now()
	err := RunFlusher(context.Background(), probe, ticks)
	if !errors.Is(err, ErrProtectionIncomplete) || !errors.Is(err, io.ErrClosedPipe) || probe.calls != 1 || probe.Snapshot().DurableSequence != 1 {
		t.Fatal(err, probe.calls)
	}
	if status := ObserveProtection(probe.Snapshot(), time.Now()); status.Recovery != document.ProtectionFailed || !status.BlockInput {
		t.Fatal(status)
	}
}

func TestProtectionPanicRetainsTraceAndFailedWAL(t *testing.T) {
	ctx := context.Background()
	backend := &walBytes{}
	wal, err := CreateWAL(ctx, backend, walTestBase(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = wal.Append(ctx, walTestRecord(), nil); err != nil {
		t.Fatal(err)
	}
	backend.panicSync = true
	ticks := make(chan time.Time, 1)
	ticks <- time.Now()
	err = RunFlusher(ctx, wal, ticks)
	var failure protectionError
	if !errors.As(err, &failure) || len(failure.DiagnosticTrace().Frames()) == 0 || !wal.Snapshot().Failed || wal.Snapshot().DurableSequence != 1 {
		t.Fatal("panic flusher не защищён", err, wal.Snapshot())
	}
}
