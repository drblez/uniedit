package worker

import (
	"context"
	"errors"
	"math"
	"sync"
)

var ErrResourceBlocked = errors.New("ресурс удерживается неподтверждённым владельцем I/O")

type ResourceKey struct {
	VolumeID, Generation uint64
	Known                bool
	SystemMetadata       bool
}

func (k ResourceKey) valid() bool {
	return k.Generation != 0 && (k.Known || k.VolumeID == 0) && (!k.SystemMetadata || k.Known && k.VolumeID == 0)
}
func resourceConflict(a, b ResourceKey) bool {
	if a.SystemMetadata != b.SystemMetadata {
		return false
	}
	if a.SystemMetadata {
		return true
	}
	if !a.Known || !b.Known {
		return true
	}
	return a.VolumeID == b.VolumeID
}

type PoolTicket struct {
	WorkerID   uint8
	Generation uint64
	Future     *Future
}
type poolSlot struct {
	role       Role
	supervisor *Supervisor
	inspected  bool
	generation uint64
}
type Pool struct {
	mu           sync.Mutex
	slots        [4]poolSlot
	nextRequest  uint64
	viewportNext bool
}

var roleSlots = struct {
	sync.Mutex
	counts map[Role]int
}{counts: make(map[Role]int)}

func acquireRoleSlot(role Role) error {
	roleSlots.Lock()
	defer roleSlots.Unlock()
	limit := 1
	if role == ViewportRole {
		limit = 2
	}
	if roleSlots.counts[role] >= limit {
		return ErrBusy
	}
	roleSlots.counts[role]++
	return nil
}
func releaseRoleSlot(role Role) { roleSlots.Lock(); defer roleSlots.Unlock(); roleSlots.counts[role]-- }

// Pool сохраняет четыре слота 1 Bulk + 2 Viewport + 1 State. Живой зависший
// процесс занимает слот; новый Pool/Supervisor не обходит общий счётчик ролей.
func NewPool(executable string, policy IOPolicy) (*Pool, error) {
	if policy.Validate() != nil {
		return nil, ErrInvalidBudget
	}
	roles := [4]Role{BulkRole, ViewportRole, ViewportRole, StateRole}
	var factories [4]ProcessFactory
	for i, role := range roles {
		factory, err := ExecFactory(executable, role)
		if err != nil {
			return nil, err
		}
		factories[i] = factory
	}
	return newPool(factories, policy)
}
func newPool(factories [4]ProcessFactory, policy IOPolicy) (*Pool, error) {
	pool := &Pool{nextRequest: 1}
	roles := [4]Role{BulkRole, ViewportRole, ViewportRole, StateRole}
	for i, role := range roles {
		supervisor, err := newSupervisor(role, factories[i], policy, pool.admit)
		if err != nil {
			for j := 0; j < i; j++ {
				pool.slots[j].supervisor.Stop()
			}
			return nil, err
		}
		pool.slots[i] = poolSlot{role: role, supervisor: supervisor, generation: 1}
	}
	return pool, nil
}
func (p *Pool) admit(keys []ResourceKey) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.admitLocked(keys)
}
func (p *Pool) admitLocked(keys []ResourceKey) error {
	for _, key := range keys {
		if !key.valid() {
			return ErrProtocol
		}
	}
	for _, slot := range p.slots {
		if slot.supervisor == nil || slot.inspected {
			continue
		}
		snapshot := slot.supervisor.Snapshot()
		if !snapshot.Stalled && !snapshot.IO.ResourceBlocked {
			continue
		}
		blocked := snapshot.Resources
		if len(blocked) == 0 {
			blocked = []ResourceKey{{Generation: 1}}
		}
		for _, requested := range keys {
			for _, held := range blocked {
				if resourceConflict(requested, held) {
					return ErrResourceBlocked
				}
			}
		}
	}
	return nil
}
func (p *Pool) Submit(ctx context.Context, role Role, resources []ResourceKey, frame Frame) (PoolTicket, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var candidates []int
	switch role {
	case BulkRole:
		candidates = []int{0}
	case StateRole:
		candidates = []int{3}
	case ViewportRole:
		first := 1
		if p.viewportNext {
			first = 2
		}
		p.viewportNext = !p.viewportNext
		candidates = []int{first, 3 - first}
	default:
		return PoolTicket{}, ErrProtocol
	}
	var lastError error
	for _, index := range candidates {
		ticket, err := p.submitLocked(ctx, index, resources, frame)
		if err == nil {
			return ticket, nil
		}
		lastError = err
		if !errors.Is(err, ErrBusy) && !errors.Is(err, ErrIOStalled) {
			return PoolTicket{}, err
		}
	}
	return PoolTicket{}, lastError
}
func (p *Pool) SubmitTo(ctx context.Context, workerID uint8, generation uint64, resources []ResourceKey, frame Frame) (PoolTicket, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if workerID < 1 || workerID > 4 {
		return PoolTicket{}, ErrProtocol
	}
	if p.slots[workerID-1].generation != generation {
		return PoolTicket{}, ErrStaleReply
	}
	return p.submitLocked(ctx, int(workerID-1), resources, frame)
}
func (p *Pool) submitLocked(ctx context.Context, index int, resources []ResourceKey, frame Frame) (PoolTicket, error) {
	if len(resources) == 0 || len(resources) > 16 {
		return PoolTicket{}, ErrProtocol
	}
	for _, key := range resources {
		if key.SystemMetadata != (frame.Header.Command == "Memory") {
			return PoolTicket{}, ErrProtocol
		}
	}
	if err := p.admitLocked(resources); err != nil {
		return PoolTicket{}, err
	}
	if frame.Header.RequestID != 0 || p.nextRequest == math.MaxUint64 {
		return PoolTicket{}, ErrProtocol
	}
	frame.Header.RequestID = p.nextRequest
	p.nextRequest++
	frame.Header.Role = p.slots[index].role
	future, err := p.slots[index].supervisor.submit(ctx, frame, resources)
	if err != nil {
		return PoolTicket{}, err
	}
	return PoolTicket{WorkerID: uint8(index + 1), Generation: p.slots[index].generation, Future: future}, nil
}
func (p *Pool) Snapshots() [4]SupervisorSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out [4]SupervisorSnapshot
	for i, slot := range p.slots {
		out[i] = slot.supervisor.Snapshot()
	}
	return out
}
func (p *Pool) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, slot := range p.slots {
		slot.supervisor.Stop()
	}
}
func (p *Pool) Wait(ctx context.Context) error {
	p.mu.Lock()
	var supervisors [4]*Supervisor
	for i, slot := range p.slots {
		supervisors[i] = slot.supervisor
	}
	p.mu.Unlock()
	var failures []error
	for _, supervisor := range supervisors {
		if err := supervisor.Wait(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Обследование выполняется отдельно после фактического выхода; это не объявление
// прерываемости зависшего драйвера и не разрешение очистить файлы живого владельца.
func (p *Pool) ConfirmInspection(workerID uint8, generation uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if workerID < 1 || workerID > 4 {
		return ErrProtocol
	}
	slot := &p.slots[workerID-1]
	if slot.generation != generation {
		return ErrStaleReply
	}
	snapshot := slot.supervisor.Snapshot()
	if snapshot.Alive || !snapshot.WaitConfirmed {
		return ErrResourceBlocked
	}
	slot.inspected = true
	return nil
}

// RestartSlot — явный новый запуск после выхода и необходимого обследования.
// Поколение меняется: старый opaque file handle не адресует файл нового процесса.
func (p *Pool) RestartSlot(workerID uint8, generation uint64, executable string, policy IOPolicy) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if workerID < 1 || workerID > 4 {
		return ErrProtocol
	}
	slot := &p.slots[workerID-1]
	if slot.generation != generation {
		return ErrStaleReply
	}
	snapshot := slot.supervisor.Snapshot()
	if snapshot.Alive || !snapshot.WaitConfirmed || (snapshot.Stalled || snapshot.IO.ResourceBlocked) && !slot.inspected {
		return ErrResourceBlocked
	}
	if slot.generation == math.MaxUint64 {
		return ErrBudgetOverflow
	}
	factory, err := ExecFactory(executable, slot.role)
	if err != nil {
		return err
	}
	supervisor, err := newSupervisor(slot.role, factory, policy, p.admit)
	if err != nil {
		return err
	}
	slot.supervisor = supervisor
	slot.generation++
	slot.inspected = false
	return nil
}

func (p *Pool) StopWorker(workerID uint8, generation uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if workerID < 1 || workerID > 4 {
		return ErrProtocol
	}
	slot := p.slots[workerID-1]
	if slot.generation != generation {
		return ErrStaleReply
	}
	slot.supervisor.Stop()
	return nil
}
func (p *Pool) WaitWorker(ctx context.Context, workerID uint8, generation uint64) error {
	p.mu.Lock()
	if workerID < 1 || workerID > 4 {
		p.mu.Unlock()
		return ErrProtocol
	}
	slot := p.slots[workerID-1]
	p.mu.Unlock()
	if slot.generation != generation {
		return ErrStaleReply
	}
	return slot.supervisor.Wait(ctx)
}
