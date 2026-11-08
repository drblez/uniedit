package app

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

type Kind string

const (
	Open      Kind = "Open"
	Search    Kind = "Search"
	Filter    Kind = "Filter"
	Export    Kind = "Export"
	Edit      Kind = "Edit"
	Save      Kind = "Save"
	Format    Kind = "Format"
	Shutdown  Kind = "Shutdown"
	Index     Kind = "Index"
	Highlight Kind = "Highlight"
)

func (kind Kind) Valid() bool {
	switch kind {
	case Open, Search, Filter, Export, Edit, Save, Format, Shutdown, Index, Highlight:
		return true
	default:
		return false
	}
}

type State string

const (
	Queued     State = "Queued"
	Running    State = "Running"
	Finalizing State = "Finalizing"
	Completed  State = "Completed"
	Cancelled  State = "Cancelled"
	Incomplete State = "Incomplete"
	Failed     State = "Failed"
)

func (state State) Terminal() bool {
	return state == Completed || state == Cancelled || state == Incomplete || state == Failed
}

type Progress struct {
	ProcessedBytes uint64
	ProcessedLines uint64
	Matches        uint64
	TotalBytes     document.Count
}

type ResourcePolicy struct {
	FileCallBudget   time.Duration
	RegexpCallBudget time.Duration
	CancelBudget     time.Duration
	QueueCapacity    uint8
	MaxProcesses     uint8
	FrameBytes       uint32
	WALFrameBytes    uint32
}

func DefaultResourcePolicy() ResourcePolicy {
	return ResourcePolicy{FileCallBudget: 2 * time.Second, RegexpCallBudget: 30 * time.Second,
		CancelBudget: time.Second, QueueCapacity: 4, MaxProcesses: 4, FrameBytes: 256 << 10, WALFrameBytes: 1 << 20}
}

func (policy ResourcePolicy) Validate() error {
	if policy.FileCallBudget <= 0 || policy.RegexpCallBudget <= 0 || policy.CancelBudget <= 0 || policy.CancelBudget > time.Second ||
		policy.QueueCapacity == 0 || policy.QueueCapacity > 4 || policy.MaxProcesses == 0 || policy.MaxProcesses > 4 ||
		policy.FrameBytes == 0 || policy.FrameBytes > 256<<10 || policy.WALFrameBytes == 0 || policy.WALFrameBytes > 1<<20 {
		return ErrInvalid
	}
	return nil
}

// CheckpointRef ссылается на версионируемый manifest, а не хранит произвольный путь.
type CheckpointRef struct {
	ID               uint64
	Generation       uint64
	ExpectedRevision document.Revision
	ProcessedBytes   uint64
}

type OperationSnapshot struct {
	ID               uint64
	Kind             Kind
	ExpectedRevision document.Revision
	State            State
	Progress         Progress
	Published        bool
	CancelRequested  bool
	PendingHandles   []uint64
	ResourcePolicy   ResourcePolicy
	Checkpoint       *CheckpointRef
	Error            error
}

type resource struct {
	handle  uint64
	release func(context.Context) error
}

// Operation не запускает горутин/таймеров. Владелец очереди вызывает Check
// с управляемыми часами и подтверждает реальный исход через Finish.
type Operation struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelCauseFunc
	deadline time.Time
	snapshot OperationSnapshot
	owned    map[uint64]func(context.Context) error
}

func NewOperation(parent context.Context, id uint64, kind Kind, expected document.Revision, deadline time.Time) (*Operation, error) {
	if parent == nil || id == 0 || !kind.Valid() {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithCancelCause(parent)
	ctx = worker.WithOperationID(ctx, id)
	return &Operation{ctx: ctx, cancel: cancel, deadline: deadline,
		snapshot: OperationSnapshot{ID: id, Kind: kind, ExpectedRevision: expected, State: Queued, ResourcePolicy: DefaultResourcePolicy()},
		owned:    make(map[uint64]func(context.Context) error)}, nil
}

func (op *Operation) Context() context.Context { return op.ctx }

func (op *Operation) Start() error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.snapshot.State != Queued {
		return ErrInvalid
	}
	if err := context.Cause(op.ctx); err != nil {
		return err
	}
	op.snapshot.State = Running
	return nil
}

func (op *Operation) Cancel() {
	op.mu.Lock()
	defer op.mu.Unlock()
	if !op.snapshot.State.Terminal() {
		op.cancel(context.Canceled)
	}
}

func (op *Operation) Check(now time.Time) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.snapshot.State.Terminal() || op.snapshot.State == Finalizing {
		return ErrTerminal
	}
	if err := context.Cause(op.ctx); err != nil {
		return err
	}
	if !op.deadline.IsZero() && !now.Before(op.deadline) {
		op.cancel(context.DeadlineExceeded)
		return context.DeadlineExceeded
	}
	return nil
}

func (op *Operation) MarkPublished() error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.snapshot.State != Running {
		return ErrInvalid
	}
	// Это запись фактического эффекта, а не разрешение начать I/O после Cancel.
	op.snapshot.Published = true
	return nil
}

func (op *Operation) SetProgress(progress Progress) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	previous := op.snapshot.Progress
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if op.snapshot.State != Running || progress.TotalBytes.Validate() != nil ||
		progress.ProcessedBytes < previous.ProcessedBytes || progress.ProcessedLines < previous.ProcessedLines ||
		progress.Matches < previous.Matches || (progress.TotalBytes.Known && progress.ProcessedBytes > progress.TotalBytes.Value) {
		return ErrInvalid
	}
	op.snapshot.Progress = progress
	return nil
}

func (op *Operation) SetResourcePolicy(policy ResourcePolicy) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.snapshot.State != Queued || policy.Validate() != nil {
		return ErrInvalid
	}
	op.snapshot.ResourcePolicy = policy
	return nil
}

func (op *Operation) SetCheckpoint(checkpoint CheckpointRef) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if op.snapshot.State != Running || checkpoint.ID == 0 || checkpoint.Generation == 0 || checkpoint.ExpectedRevision != op.snapshot.ExpectedRevision {
		return ErrInvalid
	}
	if previous := op.snapshot.Checkpoint; previous != nil && checkpoint.ProcessedBytes < previous.ProcessedBytes {
		return ErrInvalid
	}
	op.snapshot.Checkpoint = &checkpoint
	return nil
}

func (op *Operation) Own(handle uint64, release func(context.Context) error) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if handle == 0 || release == nil || op.snapshot.State.Terminal() || op.snapshot.State == Finalizing {
		return ErrInvalid
	}
	if _, exists := op.owned[handle]; exists {
		return ErrInvalid
	}
	op.owned[handle] = release
	return nil
}

func (op *Operation) Finish(ctx context.Context, outcome State, cause error) error {
	if ctx == nil || !outcome.Terminal() {
		return ErrInvalid
	}
	op.mu.Lock()
	if op.snapshot.State.Terminal() || op.snapshot.State == Finalizing {
		op.mu.Unlock()
		return ErrTerminal
	}
	if op.snapshot.State == Queued && (outcome == Completed || outcome == Incomplete) {
		op.mu.Unlock()
		return ErrInvalid
	}
	if outcome == Cancelled && op.snapshot.Published {
		op.mu.Unlock()
		return ErrPublished
	}
	if outcome == Completed && (cause != nil || (op.ctx.Err() != nil && !op.snapshot.Published)) {
		op.mu.Unlock()
		return ErrInvalid
	}
	op.snapshot.State = Finalizing
	if cause != nil {
		if typed, ok := cause.(*Error); !ok || typed == nil || typed.OperationID != op.snapshot.ID || typed.Kind != op.snapshot.Kind {
			cause = NewError(InternalFailure, op.snapshot.ID, op.snapshot.Kind, cause)
		}
	} else if outcome == Failed {
		cause = NewError(InternalFailure, op.snapshot.ID, op.snapshot.Kind, nil)
	}
	resources := make([]resource, 0, len(op.owned))
	for handle, release := range op.owned {
		resources = append(resources, resource{handle, release})
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].handle < resources[j].handle })
	id, kind := op.snapshot.ID, op.snapshot.Kind
	op.mu.Unlock()
	var failures []error
	for _, item := range resources {
		if err := Guard(id, kind, func() error { return item.release(ctx) }); err != nil {
			failures = append(failures, err)
			continue
		}
		op.mu.Lock()
		delete(op.owned, item.handle)
		op.mu.Unlock()
	}
	op.mu.Lock()
	defer op.mu.Unlock()
	if len(failures) != 0 {
		outcome = Failed
		cause = NewError(ResourceFailure, id, kind, errors.Join(append(failures, cause)...))
	}
	op.snapshot.State, op.snapshot.Error = outcome, cause
	op.cancel(cause)
	return cause
}

// ConfirmReleased вызывается владельцем процесса после фактического Wait/обследования.
// Неудачный Close не делает handle ничейным и не разрешает уничтожить Operation.
func (op *Operation) ConfirmReleased(handle uint64) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if !op.snapshot.State.Terminal() {
		return ErrInvalid
	}
	if _, exists := op.owned[handle]; !exists {
		return ErrInvalid
	}
	delete(op.owned, handle)
	return nil
}

func (op *Operation) CanDispose() bool {
	op.mu.Lock()
	defer op.mu.Unlock()
	return op.snapshot.State.Terminal() && len(op.owned) == 0
}

func (op *Operation) Snapshot() OperationSnapshot {
	op.mu.Lock()
	defer op.mu.Unlock()
	result := op.snapshot
	if result.Checkpoint != nil {
		checkpoint := *result.Checkpoint
		result.Checkpoint = &checkpoint
	}
	result.CancelRequested = op.ctx.Err() != nil && !result.State.Terminal()
	result.PendingHandles = make([]uint64, 0, len(op.owned))
	for handle := range op.owned {
		result.PendingHandles = append(result.PendingHandles, handle)
	}
	sort.Slice(result.PendingHandles, func(i, j int) bool { return result.PendingHandles[i] < result.PendingHandles[j] })
	return result
}
