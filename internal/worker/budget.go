// Package worker ограничивает фоновые процессы, рабочие порции и ресурсы.
package worker

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

var (
	ErrNoMemory       = errors.New("недостаточно подтверждённого бюджета памяти")
	ErrUnproven       = errors.New("верхняя оценка пиковой памяти не доказана")
	ErrStaleMemory    = errors.New("нет актуального измерения памяти")
	ErrBudgetOverflow = errors.New("переполнение ресурсной оценки")
	ErrBusy           = errors.New("ресурс или очередь заняты")
	ErrInvalidBudget  = errors.New("недопустимая ресурсная политика")
)

type Role string

const (
	BulkRole        Role = "Bulk"
	ViewportRole    Role = "Viewport"
	StateRole       Role = "State"
	BulkWorkers          = 1
	ViewportWorkers      = 2
	StateWorkers         = 1
	QueueCapacity        = 4
	MaxPayloadBytes      = 256 << 10
)

type MemoryProfile string

const (
	Browsing MemoryProfile = "Browse"
	Editing  MemoryProfile = "Edit"
)

type BufferChoice string

const (
	FullBuffer     BufferChoice = "Full"
	WindowedBuffer BufferChoice = "Windowed"
)

type PeakEstimate struct {
	Known        bool
	NativeText   uint64
	NativeStyles uint64
	LineIndexes  uint64
	Layout       uint64
	Decode       uint64
	Snapshots    uint64
	History      uint64
	GoBuffers    uint64
	Queues       uint64
	OtherWorkers uint64
}

func (peak PeakEstimate) Bytes() (uint64, error) {
	if !peak.Known {
		return 0, ErrUnproven
	}
	value := uint64(1024) // Включает учёт самого кредита и метаданных управления.
	for _, part := range []uint64{peak.NativeText, peak.NativeStyles, peak.LineIndexes, peak.Layout,
		peak.Decode, peak.Snapshots, peak.History, peak.GoBuffers, peak.Queues, peak.OtherWorkers} {
		if part > math.MaxUint64-value {
			return 0, ErrBudgetOverflow
		}
		value += part
	}
	return value, nil
}

type MemorySnapshot struct {
	AvailableBytes uint64
	RSSBytes       uint64
	ObservedAt     time.Time
}

type BudgetConfig struct {
	// MaxAllocationBytes ограничивает дополнительный peak одной операции; ноль
	// использует весь безопасный доступный бюджет ОС. Это лимит RAM, не файла/root.
	MaxAllocationBytes   uint64
	OSReserveBytes       uint64
	PriorityReserveBytes uint64
	BrowseRSSBytes       uint64
	MaxSnapshotAge       time.Duration
	MaxPending           int
}

func DefaultBudget() BudgetConfig {
	return BudgetConfig{OSReserveBytes: 64 << 20, PriorityReserveBytes: 24 << 20,
		BrowseRSSBytes: 512 << 20, MaxSnapshotAge: 250 * time.Millisecond, MaxPending: 32}
}

type claim struct {
	bytes     uint64
	grantedAt time.Time
}

type BudgetStats struct {
	Pending       int
	ReservedBytes uint64
}

type MemoryGovernor struct {
	mu       sync.Mutex
	config   BudgetConfig
	memory   MemorySnapshot
	pending  map[uint64]claim
	reserved uint64
	nextID   uint64
}

func NewMemoryGovernor(config BudgetConfig) (*MemoryGovernor, error) {
	if config.MaxSnapshotAge <= 0 || config.MaxSnapshotAge > 2*time.Second || config.MaxPending < 1 || config.MaxPending > 32 ||
		config.BrowseRSSBytes == 0 || config.BrowseRSSBytes > 512<<20 {
		return nil, ErrInvalidBudget
	}
	return &MemoryGovernor{config: config, pending: make(map[uint64]claim), nextID: 1}, nil
}

func (governor *MemoryGovernor) UpdateMemory(snapshot MemorySnapshot) error {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	return governor.updateMemory(snapshot)
}

func (governor *MemoryGovernor) updateMemory(snapshot MemorySnapshot) error {
	if snapshot.ObservedAt.IsZero() || snapshot.RSSBytes == 0 || snapshot.ObservedAt.Before(governor.memory.ObservedAt) {
		return ErrStaleMemory
	}
	governor.memory = snapshot
	return nil
}

// Reserve принимает доказанную оценку дополнительных, ещё не сделанных аллокаций.
// В ней нет размера файла: Full строится порциями с новой оценкой перед каждой.
func (governor *MemoryGovernor) Reserve(ctx context.Context, role Role, profile MemoryProfile, peak PeakEstimate, now time.Time) (*MemoryLease, error) {
	if ctx == nil || (role != BulkRole && role != ViewportRole && role != StateRole) || (profile != Browsing && profile != Editing) {
		return nil, ErrInvalidBudget
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bytes, err := peak.Bytes()
	if err != nil {
		return nil, err
	}
	governor.mu.Lock()
	defer governor.mu.Unlock()
	if governor.config.MaxAllocationBytes != 0 && bytes > governor.config.MaxAllocationBytes {
		return nil, ErrNoMemory
	}
	memory := governor.memory
	if memory.ObservedAt.IsZero() || now.Before(memory.ObservedAt) || now.Sub(memory.ObservedAt) > governor.config.MaxSnapshotAge {
		return nil, ErrStaleMemory
	}
	if len(governor.pending) >= governor.config.MaxPending {
		return nil, ErrBusy
	}
	available := memory.AvailableBytes
	for _, reserve := range []uint64{governor.config.OSReserveBytes, governor.reserved} {
		if reserve > available {
			return nil, ErrNoMemory
		}
		available -= reserve
	}
	if role == BulkRole {
		if governor.config.PriorityReserveBytes > available {
			return nil, ErrNoMemory
		}
		available -= governor.config.PriorityReserveBytes
	}
	if bytes > available {
		return nil, ErrNoMemory
	}
	if profile == Browsing {
		ceiling := governor.config.BrowseRSSBytes
		if memory.RSSBytes > ceiling || governor.reserved > ceiling-memory.RSSBytes || bytes > ceiling-memory.RSSBytes-governor.reserved {
			return nil, ErrNoMemory
		}
	}
	if governor.nextID == math.MaxUint64 {
		return nil, ErrBudgetOverflow
	}
	id := governor.nextID
	governor.nextID++
	governor.pending[id] = claim{bytes: bytes, grantedAt: now}
	governor.reserved += bytes
	return &MemoryLease{owner: governor, id: id}, nil
}

func (governor *MemoryGovernor) ChooseBuffer(ctx context.Context, profile MemoryProfile, full, window PeakEstimate, now time.Time) (BufferChoice, *MemoryLease, error) {
	lease, err := governor.Reserve(ctx, BulkRole, profile, full, now)
	if err == nil {
		return FullBuffer, lease, nil
	}
	if !errors.Is(err, ErrNoMemory) && !errors.Is(err, ErrUnproven) {
		return "", nil, err
	}
	lease, err = governor.Reserve(ctx, ViewportRole, profile, window, now)
	if err != nil {
		return "", nil, err
	}
	return WindowedBuffer, lease, nil
}

func (governor *MemoryGovernor) Stats() BudgetStats {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	return BudgetStats{Pending: len(governor.pending), ReservedBytes: governor.reserved}
}

// ReserveChunk уменьшает только рабочую порцию. Повторение порций не ограничивает
// общий объём документа. bytesPerInput включает все временные копии/декодирование.
func (governor *MemoryGovernor) ReserveChunk(ctx context.Context, role Role, profile MemoryProfile, requested, bytesPerInput uint64, fixed PeakEstimate, now time.Time) (uint32, *MemoryLease, error) {
	if requested == 0 || bytesPerInput == 0 {
		return 0, nil, ErrInvalidBudget
	}
	size := min(requested, uint64(MaxPayloadBytes))
	for {
		if size > (math.MaxUint64-fixed.GoBuffers)/bytesPerInput {
			return 0, nil, ErrBudgetOverflow
		}
		peak := fixed
		peak.GoBuffers += size * bytesPerInput
		lease, err := governor.Reserve(ctx, role, profile, peak, now)
		if err == nil {
			return uint32(size), lease, nil
		}
		if !errors.Is(err, ErrNoMemory) || size == 1 {
			return 0, nil, err
		}
		size /= 2
	}
}

type MemoryLease struct {
	owner *MemoryGovernor
	id    uint64
}

// Allocated заменяет резерв новым измерением ОС после аллокации, не учитывая
// выделенную память дважды. До подтверждения резерв продолжает действовать.
func (lease *MemoryLease) Allocated(snapshot MemorySnapshot) error {
	governor := lease.owner
	governor.mu.Lock()
	defer governor.mu.Unlock()
	claim, exists := governor.pending[lease.id]
	if !exists || snapshot.ObservedAt.Before(claim.grantedAt) {
		return ErrStaleMemory
	}
	if err := governor.updateMemory(snapshot); err != nil {
		return err
	}
	governor.reserved -= claim.bytes
	delete(governor.pending, lease.id)
	return nil
}

// Release отменяет ещё не использованный резерв; после Allocated ничего не меняет.
func (lease *MemoryLease) Release() {
	governor := lease.owner
	governor.mu.Lock()
	defer governor.mu.Unlock()
	if claim, exists := governor.pending[lease.id]; exists {
		governor.reserved -= claim.bytes
		delete(governor.pending, lease.id)
	}
}

// SetMaxAllocation ограничивает дополнительный peak будущих Reserve значением
// bytes; ноль возвращает политику безопасной доступной памяти ОС. Уже выданные
// leases сохраняют учёт до Release. Метод не выделяет память и не ограничивает
// размер документа, поэтому изменение бюджета не уничтожает root или undo.
func (governor *MemoryGovernor) SetMaxAllocation(bytes uint64) {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	governor.config.MaxAllocationBytes = bytes
}
