package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTypedNilFailureDoesNotPanic(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Open, 1, time.Time{})
	var fault *Error
	if err := op.Finish(context.Background(), Failed, fault); err == nil || op.Snapshot().State != Failed {
		t.Fatal("типизированная пустая ошибка не завершена безопасно")
	}
}

func TestCancellationRequiresConfirmedStop(t *testing.T) {
	op, err := NewOperation(context.Background(), 1, Search, 2, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err = op.Start(); err != nil {
		t.Fatal(err)
	}
	op.Cancel()
	if op.Snapshot().State != Running || !errors.Is(op.Context().Err(), context.Canceled) {
		t.Fatal("запрос отмены выдан за подтверждённое завершение")
	}
	if err = op.Finish(context.Background(), Cancelled, nil); err != nil {
		t.Fatal(err)
	}
	if err = op.Finish(context.Background(), Completed, nil); !errors.Is(err, ErrTerminal) {
		t.Fatalf("повторное завершение принято: %v", err)
	}
}

func TestPublishedOperationCannotBecomeCancelled(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Save, 2, time.Time{})
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	if err := op.MarkPublished(); err != nil {
		t.Fatal(err)
	}
	op.Cancel()
	if err := op.Finish(context.Background(), Cancelled, nil); !errors.Is(err, ErrPublished) {
		t.Fatalf("публикация отменена задним числом: %v", err)
	}
	if err := op.Finish(context.Background(), Completed, nil); err != nil {
		t.Fatal(err)
	}
}

func TestHandlesAreReleasedExactlyOnce(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Search, 2, time.Time{})
	count := 0
	if err := op.Own(9, func(context.Context) error { count++; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := op.Own(9, func(context.Context) error { return nil }); err == nil {
		t.Fatal("два владельца handle")
	}
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	if err := op.Finish(context.Background(), Completed, nil); err != nil {
		t.Fatal(err)
	}
	if err := op.Finish(context.Background(), Completed, nil); !errors.Is(err, ErrTerminal) {
		t.Fatal(err)
	}
	if count != 1 || !op.CanDispose() {
		t.Fatalf("освобождение handle: %d, %+v", count, op.Snapshot())
	}
}

func TestUnreleasedResourceRetainsOwnerAndCause(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Save, 2, time.Time{})
	fault := errors.New("private synthetic path /uniedit-secret-fixture")
	if err := op.Own(9, func(context.Context) error { return fault }); err != nil {
		t.Fatal(err)
	}
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	err := op.Finish(context.Background(), Completed, nil)
	if !errors.Is(err, fault) || op.CanDispose() || op.Snapshot().State != Failed {
		t.Fatalf("потерян владелец/ошибка: %v %+v", err, op.Snapshot())
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("ошибка раскрывает приватный контекст")
	}
	if err := op.ConfirmReleased(9); err != nil || !op.CanDispose() {
		t.Fatalf("подтверждённое освобождение не учтено: %v", err)
	}
}

func TestDeadlineUsesSuppliedClockAndDoesNotInventStop(t *testing.T) {
	deadline := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	op, _ := NewOperation(context.Background(), 1, Search, 2, deadline)
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	if err := op.Check(deadline.Add(-time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	if err := op.Check(deadline); !errors.Is(err, context.DeadlineExceeded) || op.Snapshot().State != Running {
		t.Fatalf("deadline без фактического stop: %v %+v", err, op.Snapshot())
	}
}

func TestConcurrentFinishHasOneWinner(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Search, 2, time.Time{})
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); results <- op.Finish(context.Background(), Completed, nil) }()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrTerminal) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("терминальных исходов: %d", winners)
	}
}

func TestQueuedOperationCannotReportCompleted(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Search, 2, time.Time{})
	if err := op.Finish(context.Background(), Completed, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("невыполненная операция завершена успешно: %v", err)
	}
}

func TestPanicBoundaryPreservesSafeStack(t *testing.T) {
	err := Guard(1, Edit, func() error { panic("synthetic secret document text") })
	var fault *Error
	if !errors.As(err, &fault) || fault.Code != PanicFailure || len(fault.Stack) == 0 {
		t.Fatalf("не зарегистрирован безопасный стек: %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("паника раскрыла содержимое")
	}
	for _, frame := range fault.Stack {
		if strings.ContainsAny(frame.File, "/\\") {
			t.Fatal("стек содержит абсолютный путь")
		}
	}
}

func TestFailedOperationDoesNotExposeRawCause(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Save, 2, time.Time{})
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("synthetic secret document path")
	err := op.Finish(context.Background(), Failed, cause)
	if err == nil || !errors.Is(err, cause) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("небезопасный контекст ошибки: %v", err)
	}
}

func TestCheckpointAndResourcePolicyAreValidatedAndCopied(t *testing.T) {
	op, _ := NewOperation(context.Background(), 1, Search, 2, time.Time{})
	policy := DefaultResourcePolicy()
	policy.RegexpCallBudget = time.Minute
	if err := op.SetResourcePolicy(policy); err != nil {
		t.Fatal(err)
	}
	if err := op.Start(); err != nil {
		t.Fatal(err)
	}
	if err := op.SetResourcePolicy(policy); !errors.Is(err, ErrInvalid) {
		t.Fatal("политика поменялась внутри уже принятой операции")
	}
	if err := op.SetCheckpoint(CheckpointRef{ID: 1, Generation: 1, ExpectedRevision: 3}); err == nil {
		t.Fatal("принята контрольная точка другой версии")
	}
	if err := op.SetCheckpoint(CheckpointRef{ID: 1, Generation: 1, ExpectedRevision: 2, ProcessedBytes: 100}); err != nil {
		t.Fatal(err)
	}
	snapshot := op.Snapshot()
	snapshot.Checkpoint.ProcessedBytes = 0
	if op.Snapshot().Checkpoint.ProcessedBytes != 100 || op.Snapshot().ResourcePolicy.RegexpCallBudget != time.Minute {
		t.Fatal("снимок изменил исходную операцию")
	}
	op.Cancel()
	if err := op.SetCheckpoint(CheckpointRef{ID: 1, Generation: 1, ExpectedRevision: 2, ProcessedBytes: 200}); err == nil {
		t.Fatal("принят результат после запроса отмены")
	}
}
