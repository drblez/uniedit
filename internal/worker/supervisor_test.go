package worker

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type simulatedProcess struct {
	callKind                               platform.CallKind
	handler                                Handler
	role                                   Role
	startGate, exitGate, actionRelease     chan struct{}
	actionStarted, handlerDone, serverDone chan struct{}
	startOnce, handlerOnce                 sync.Once
	mu                                     sync.Mutex
	client, child                          net.Conn
	waitCalls, killCalls, starts           atomic.Int32
	ignoreKill                             bool
}

func simulatedChild(ignoreKill bool) *simulatedProcess {
	return &simulatedProcess{exitGate: make(chan struct{}), actionRelease: make(chan struct{}), actionStarted: make(chan struct{}), handlerDone: make(chan struct{}), serverDone: make(chan struct{}), ignoreKill: ignoreKill}
}
func (p *simulatedProcess) Start() (io.ReadCloser, io.WriteCloser, error) {
	p.starts.Add(1)
	if p.startGate != nil {
		<-p.startGate
	}
	client, child := net.Pipe()
	p.mu.Lock()
	p.client, p.child = client, child
	p.mu.Unlock()
	role := p.role
	if role == "" {
		role = StateRole
	}
	handler := p.handler
	if handler == nil {
		handler = handlerFunc(func(ctx context.Context, _ Frame, gate platform.IOGate, _ *JobOutput) (Frame, error) {
			defer p.handlerOnce.Do(func() { close(p.handlerDone) })
			token, err := gate.AcquireFile(ctx)
			if err != nil {
				return Frame{}, err
			}
			kind := p.callKind
			if kind == "" {
				kind = platform.ReadCall
			}
			publishing := kind == platform.RenameCall || kind == platform.LinkCall || kind == platform.ReplaceFileCall
			err = gate.Do(ctx, platform.IOCall{Kind: kind, Handle: token, Bytes: 1, Publishing: publishing}, func() error {
				p.startOnce.Do(func() { close(p.actionStarted) })
				if p.ignoreKill {
					<-p.actionRelease
				} else {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-p.actionRelease:
					}
				}
				return nil
			})
			return Frame{}, err
		})
	}
	server, _ := NewServer(role, handler)
	go func() { defer close(p.serverDone); _ = server.Run(context.Background(), child, child) }()
	return client, client, nil
}
func (p *simulatedProcess) Kill() error {
	p.killCalls.Add(1)
	if p.ignoreKill {
		return nil
	}
	p.mu.Lock()
	child := p.child
	p.mu.Unlock()
	if child == nil {
		return ErrBusy
	}
	return child.Close()
}
func (p *simulatedProcess) Wait() error {
	p.waitCalls.Add(1)
	if p.ignoreKill {
		<-p.exitGate
	}
	<-p.serverDone
	return nil
}
func (p *simulatedProcess) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client == nil {
		return 0
	}
	return 12345
}
func awaitResult(t *testing.T, future *Future) CallResult {
	t.Helper()
	select {
	case result := <-future.Result():
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("нет конечного ответа")
		return CallResult{}
	}
}

func TestSupervisorCancelWaitsForRealExitWithinBudget(t *testing.T) {
	p := simulatedChild(false)
	policy := DefaultIOPolicy()
	policy.PollInterval = 5 * time.Millisecond
	s, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, policy)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	future, err := s.Submit(ctx, Frame{Header: requestFor(1)})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.actionStarted:
	case <-time.After(time.Second):
		t.Fatal("действие не началось")
	}
	started := time.Now()
	cancel()
	result := awaitResult(t, future)
	if !errors.Is(result.Err, context.Canceled) || time.Since(started) > time.Second || !s.Snapshot().WaitConfirmed {
		t.Fatal("неподтверждённая отмена", result, s.Snapshot())
	}
	if p.waitCalls.Load() != 1 || p.starts.Load() != 1 {
		t.Fatal("владельцы Start/Wait", p.waitCalls.Load(), p.starts.Load())
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), time.Second)
	defer waitCancel()
	if err = s.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
}

// TestSupervisorOverdueCallCompletesWithoutCancel проверяет, что файловый шаг
// дольше FileBudget только помечается Overdue и завершается успешно: при
// загруженном процессоре срок по часам не отличает медленный вызов от зависшего.
func TestSupervisorOverdueCallCompletesWithoutCancel(t *testing.T) {
	p := simulatedChild(false)
	policy := DefaultIOPolicy()
	policy.FileBudget = 30 * time.Millisecond
	policy.PollInterval = 5 * time.Millisecond
	s, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	future, err := s.Submit(context.Background(), Frame{Header: requestFor(1)})
	if err != nil {
		t.Fatal(err)
	}
	<-p.actionStarted
	for deadline := time.Now().Add(time.Second); !s.Snapshot().IO.Overdue; {
		if time.Now().After(deadline) {
			t.Fatal("долгий шаг не отмечен", s.Snapshot().IO)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if p.killCalls.Load() != 0 {
		t.Fatal("долгий шаг прерван")
	}
	close(p.actionRelease)
	if result := awaitResult(t, future); result.Err != nil || s.Snapshot().IO.Overdue {
		t.Fatal(result, s.Snapshot().IO)
	}
}

func TestSupervisorStallRetainsWaitOwnerAndDoesNotRestart(t *testing.T) {
	p := simulatedChild(true)
	policy := DefaultIOPolicy()
	policy.FileBudget = 50 * time.Millisecond
	policy.CancelGrace = 25 * time.Millisecond
	policy.CancelBudget = 100 * time.Millisecond
	policy.PollInterval = 5 * time.Millisecond
	s, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, policy)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	future, err := s.Submit(ctx, Frame{Header: requestFor(1)})
	if err != nil {
		t.Fatal(err)
	}
	<-p.actionStarted
	cancel()
	result := awaitResult(t, future)
	if !errors.Is(result.Err, ErrIOStalled) || !s.Snapshot().Alive || s.Snapshot().WaitConfirmed || p.waitCalls.Load() != 1 || p.killCalls.Load() == 0 {
		t.Fatal("непрерываемый владелец потерян", result, s.Snapshot())
	}
	if _, err = s.Submit(context.Background(), Frame{Header: requestFor(2)}); !errors.Is(err, ErrIOStalled) {
		t.Fatal("замещающий запрос принят", err)
	}
	if p.starts.Load() != 1 {
		t.Fatal("процесс перезапущен")
	}
	close(p.actionRelease)
	close(p.exitGate)
	waitCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = s.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
	if s.Snapshot().Alive || !s.Snapshot().WaitConfirmed || p.waitCalls.Load() != 1 {
		t.Fatal("поздний фактический выход не учтён", s.Snapshot())
	}
}

func TestSupervisorQueueIsBoundedDuringBlockedStart(t *testing.T) {
	p := simulatedChild(false)
	p.startGate = make(chan struct{})
	policy := DefaultIOPolicy()
	policy.CancelGrace = 25 * time.Millisecond
	policy.CancelBudget = 100 * time.Millisecond
	policy.PollInterval = 5 * time.Millisecond
	s, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, policy)
	if err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= QueueCapacity; i++ {
		if _, err = s.Submit(context.Background(), Frame{Header: requestFor(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Submit(context.Background(), Frame{Header: requestFor(5)}); !errors.Is(err, ErrBusy) {
		t.Fatal("очередь переполнена", err)
	}
	s.Stop()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for !s.Snapshot().Stalled {
		select {
		case <-deadline.C:
			t.Fatal("нет срока отмены Start", s.Snapshot())
		case <-time.After(5 * time.Millisecond):
		}
	}
	close(p.startGate)
	waitCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = s.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
}

func TestSlowConsumerBackpressuresWithoutCancellingOrTotalDeadline(t *testing.T) {
	p := simulatedChild(false)
	p.handler = handlerFunc(func(_ context.Context, _ Frame, _ platform.IOGate, output *JobOutput) (Frame, error) {
		for i := 0; i < 12; i++ {
			if err := output.Emit(CommitBatchMessage, []byte{byte(i)}); err != nil {
				return Frame{}, err
			}
		}
		return Frame{}, nil
	})
	policy := DefaultIOPolicy()
	policy.FileBudget = 30 * time.Millisecond
	policy.PollInterval = 5 * time.Millisecond
	s, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	future, err := s.Submit(context.Background(), Frame{Header: requestFor(1)})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(75 * time.Millisecond)
	count := 0
	for frame := range future.Events() {
		if len(frame.Payload) != 1 || int(frame.Payload[0]) != count {
			t.Fatal("batch потерян/переставлен", count, frame)
		}
		count++
	}
	result := awaitResult(t, future)
	if result.Err != nil || count != 12 {
		t.Fatal("медленный потребитель вызвал отмену", count, result)
	}
}

func TestSupervisorAllFileKindsRetainUninterruptibleOwner(t *testing.T) {
	for _, kind := range []platform.CallKind{platform.OpenCall, platform.StatCall, "Enumerate", platform.PermissionsCall, platform.ReadCall, platform.WriteCall, platform.ShrinkCall, platform.SyncCall, platform.CloseCall, platform.RenameCall, platform.LinkCall, platform.UnlinkCall, platform.ReplaceFileCall} {
		t.Run(string(kind), func(t *testing.T) {
			p := simulatedChild(true)
			p.callKind = kind
			policy := DefaultIOPolicy()
			policy.FileBudget = 30 * time.Millisecond
			policy.CancelGrace = 10 * time.Millisecond
			policy.CancelBudget = 70 * time.Millisecond
			policy.PollInterval = 5 * time.Millisecond
			s, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, policy)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			future, err := s.Submit(ctx, Frame{Header: requestFor(1)})
			if err != nil {
				t.Fatal(err)
			}
			<-p.actionStarted
			cancel()
			result := awaitResult(t, future)
			if !errors.Is(result.Err, ErrIOStalled) || !result.IO.ResourceBlocked || p.waitCalls.Load() != 1 || p.starts.Load() != 1 {
				t.Fatal("владелец потерян", result, s.Snapshot())
			}
			if (kind == platform.RenameCall || kind == platform.LinkCall || kind == platform.ReplaceFileCall) && result.IO.Outcome != "RecoveryRequired" {
				t.Fatal("публикация объявлена отменённой", result.IO)
			}
			close(p.actionRelease)
			close(p.exitGate)
			waitCtx, waitCancel := context.WithTimeout(context.Background(), time.Second)
			defer waitCancel()
			if err = s.Wait(waitCtx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.handlerDone:
			case <-waitCtx.Done():
				t.Fatal("callback потерял владельца")
			}
		})
	}
}

func TestSupervisorPanicDoesNotReleaseSlotBeforeWait(t *testing.T) {
	p := simulatedChild(false)
	s, err := newSupervisor(StateRole, func() (ChildProcess, error) { return p, nil }, DefaultIOPolicy(), func([]ResourceKey) error { panic("private request text") })
	if err != nil {
		t.Fatal(err)
	}
	future, err := s.Submit(context.Background(), Frame{Header: requestFor(1)})
	if err != nil {
		t.Fatal(err)
	}
	result := awaitResult(t, future)
	var fault *WorkerPanic
	if !errors.As(result.Err, &fault) || fault == nil || len(fault.DiagnosticTrace().Frames()) == 0 {
		t.Fatal("panic потерял безопасный контекст", result)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.Snapshot().WaitConfirmed || s.Snapshot().Alive || p.waitCalls.Load() != 1 {
		t.Fatal("живой процесс потерял владельца", s.Snapshot(), p.waitCalls.Load())
	}
}
