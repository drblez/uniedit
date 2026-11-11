package worker

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPoolKeepsFourRoleSlotsAndBlocksOnlyIdentifiedVolume(t *testing.T) {
	roles := [4]Role{BulkRole, ViewportRole, ViewportRole, StateRole}
	var children [4]*simulatedProcess
	var factories [4]ProcessFactory
	for i, role := range roles {
		p := simulatedChild(i == 0)
		p.role = role
		children[i] = p
		if i != 0 {
			close(p.actionRelease)
		}
		factories[i] = func() (ChildProcess, error) { return p, nil }
	}
	policy := DefaultIOPolicy()
	policy.FileBudget = 100 * time.Millisecond
	policy.CancelGrace = 25 * time.Millisecond
	policy.CancelBudget = 100 * time.Millisecond
	policy.PollInterval = 5 * time.Millisecond
	pool, err := newPool(factories, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	frame := Frame{Header: Header{Kind: StartMessage, OperationID: 1}}
	// Зависший вызов по сроку не отменяется: отмену запрашивает пользователь.
	stuck, stop := context.WithCancel(context.Background())
	defer stop()
	ticket, err := pool.Submit(stuck, BulkRole, []ResourceKey{{VolumeID: 42, Generation: 1, Known: true}}, frame)
	if err != nil {
		t.Fatal(err)
	}
	<-children[0].actionStarted
	stop()
	result := awaitResult(t, ticket.Future)
	if !errors.Is(result.Err, ErrIOStalled) {
		t.Fatal(result)
	}
	// Ответ IOStalled не освобождает RAM физически живого owner.
	released := 0
	pool.retainAdmission(ticket.WorkerID, ticket.Generation, func() { released++ })
	if count := pool.CollectExitedAdmissions(); count != 0 || released != 0 {
		t.Fatal(count, released)
	}
	if _, err = pool.Submit(context.Background(), ViewportRole, []ResourceKey{{VolumeID: 42, Generation: 2, Known: true}}, frame); !errors.Is(err, ErrResourceBlocked) {
		t.Fatal("том зависшего процесса доступен", err)
	}
	if _, err = NewSupervisor(StateRole, factories[3], policy); !errors.Is(err, ErrBusy) {
		t.Fatal("пятый слот создан", err)
	}
	working, err := pool.Submit(context.Background(), ViewportRole, []ResourceKey{{VolumeID: 43, Generation: 1, Known: true}}, frame)
	if err != nil {
		t.Fatal("незатронутый том заблокирован", err)
	}
	if result := awaitResult(t, working.Future); result.Err != nil {
		t.Fatal(result)
	}
	if err = pool.ConfirmInspection(ticket.WorkerID, ticket.Generation); !errors.Is(err, ErrResourceBlocked) {
		t.Fatal("живой владелец объявлен обследованным", err)
	}
	close(children[0].actionRelease)
	close(children[0].exitGate)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = pool.slots[0].supervisor.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if count := pool.CollectExitedAdmissions(); count != 1 || released != 1 {
		t.Fatal(count, released)
	}
	if count := pool.CollectExitedAdmissions(); count != 0 || released != 1 {
		t.Fatal("повторный release", count, released)
	}
	if _, err = pool.Submit(context.Background(), ViewportRole, []ResourceKey{{VolumeID: 42, Generation: 2, Known: true}}, frame); !errors.Is(err, ErrResourceBlocked) {
		t.Fatal("обследование после выхода пропущено", err)
	}
	if err = pool.ConfirmInspection(ticket.WorkerID, ticket.Generation); err != nil {
		t.Fatal(err)
	}
	for i, p := range children {
		if p.starts.Load() != 1 {
			t.Fatal("автоматическая замена процесса", i, p.starts.Load())
		}
	}
}
