package worker

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
)

// ErrResourceBlocked — ресурс удерживается неподтверждённым владельцем I/O.
var ErrResourceBlocked = errors.New("ресурс удерживается неподтверждённым владельцем I/O")

// ResourceKey связывает VolumeID и ненулевую Generation с известностью Known.
// Неизвестный том (Known=false, VolumeID=0) конфликтует со всеми файлами.
// SystemMetadata допускается только для известного VolumeID=0 и отделяет
// измерение памяти от пользовательского файлового пространства.
type ResourceKey struct {
	VolumeID, Generation uint64
	Known                bool
	SystemMetadata       bool
}

// valid проверяет ненулевое поколение и различение неизвестного тома/system metadata.
func (k ResourceKey) valid() bool {
	return k.Generation != 0 && (k.Known || k.VolumeID == 0) && (!k.SystemMetadata || k.Known && k.VolumeID == 0)
}

// resourceConflict блокирует все неизвестные файловые тома, но отделяет
// системную Memory metadata от пользовательских файловых ресурсов.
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

// PoolTicket связывает workerID 1..4, его physical Generation и owned Future.
// Request обрабатывает только этот owner; замена generation инвалидирует
// capability, а Future требует drain событий и чтение терминального Result.
type PoolTicket struct {
	WorkerID   uint8
	Generation uint64
	Future     *Future
}

// poolSlot связывает role/supervisor/generation и inspected разрешение
// на явный restart после физического Wait и обследования спорного ресурса.
type poolSlot struct {
	role       Role
	supervisor *Supervisor
	inspected  bool
	generation uint64
}

// Pool удерживает четыре physical slots и не создаёт замену живому owner.
// mu защищает slots/nextRequest/viewportNext/heldAdmissions, readonlyRecovery
// сериализует восстановление читателей; bulkAccess — единственный кредит
// длинного derived задания, уступающего интерактивной работе.
type Pool struct {
	mu sync.Mutex
	// readonlyRecovery сериализует Wait/inspection/restart между foreground и search.
	readonlyRecovery sync.Mutex
	slots            [4]poolSlot
	nextRequest      uint64
	viewportNext     bool
	// heldAdmissions сохраняет допуск RAM физически живого IOStalled owner.
	// Один завершённый аварией запрос закрывает slot до Wait/нового поколения.
	heldAdmissions [4][]heldAdmission
	// bulkAccess сериализует длинные derived операции; foreground requests
	// вытесняют только безопасные порции фона, не создавая дополнительных workers.
	bulkAccess     chan struct{}
	bulkForeground atomic.Int64
}

// heldAdmission принадлежит pool после ответа без подтверждённого выхода owner.
// heldAdmission связывает generation с release callback RAM неизвестного owner.
type heldAdmission struct {
	generation uint64
	release    func()
}

// retainAdmission оставляет RAM зарезервированной до подтверждённого Wait.
// Вызывается только для реально отправленного запроса с StalledPhase.
func (p *Pool) retainAdmission(workerID uint8, generation uint64, release func()) {
	p.mu.Lock()
	slot := p.slots[workerID-1]
	snapshot := slot.supervisor.Snapshot()
	if generation < slot.generation || generation == slot.generation && snapshot.WaitConfirmed && !snapshot.Alive {
		p.mu.Unlock()
		release()
		return
	}
	p.heldAdmissions[workerID-1] = append(p.heldAdmissions[workerID-1], heldAdmission{generation, release})
	p.mu.Unlock()
}

// CollectExitedAdmissions освобождает только допуски owners с подтверждённым
// выходом. Возвращает число освобождённых допусков. Метод не выполняет I/O и может
// вызываться coordinator при обновлении измерения RAM и во время shutdown.
func (p *Pool) CollectExitedAdmissions() int {
	p.mu.Lock()
	var releases []func()
	for i, held := range p.heldAdmissions {
		slot := p.slots[i]
		snapshot := slot.supervisor.Snapshot()
		remaining := held[:0]
		for _, admission := range held {
			if admission.generation < slot.generation || admission.generation == slot.generation && snapshot.WaitConfirmed && !snapshot.Alive {
				releases = append(releases, admission.release)
			} else {
				remaining = append(remaining, admission)
			}
		}
		for n := len(remaining); n < len(held); n++ {
			held[n] = heldAdmission{}
		}
		p.heldAdmissions[i] = remaining
	}
	p.mu.Unlock()
	for _, release := range releases {
		release()
	}
	return len(releases)
}

// roleSlots ограничивает число owners каждой роли во всём процессе, включая
// непроверенные зависшие Supervisor прежнего Pool до физического Wait.
var roleSlots = struct {
	sync.Mutex
	counts map[Role]int
}{counts: make(map[Role]int)}

// acquireRoleSlot резервирует process-wide слот роли до запуска Supervisor.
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

// releaseRoleSlot снимает process-wide кредит лишь после завершения владельца Supervisor.
func releaseRoleSlot(role Role) { roleSlots.Lock(); defer roleSlots.Unlock(); roleSlots.counts[role]-- }

// Pool сохраняет четыре слота 1 Bulk + 2 Viewport + 1 State. Живой зависший
// процесс занимает слот; новый Pool/Supervisor не обходит общий счётчик ролей.
// NewPool принимает абсолютный executable собственного worker и checked policy.
// Возвращает Pool с четырьмя асинхронно запускаемыми owners (Bulk, два Viewport,
// State) либо ошибку пути/policy/занятых глобальных слотов. Успех не означает Hello
// Ready: caller проверяет Snapshots. Владелец обязан Stop и Wait, неизвестный
// выход не разрешает создавать замену или освобождать закреплённые данные.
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

// newPool создаёт четыре supervisors заданных фабрик; при частичном отказе
// запрашивает Stop уже созданных actor owners, не выдавая свободные слоты до их выхода.
func newPool(factories [4]ProcessFactory, policy IOPolicy) (*Pool, error) {
	pool := &Pool{nextRequest: 1, bulkAccess: make(chan struct{}, 1)}
	pool.bulkAccess <- struct{}{}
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

// admit проверяет resource keys под mutex пула перед принятием нового запроса.
func (p *Pool) admit(keys []ResourceKey) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.admitLocked(keys)
}

// admitLocked запрещает конфликты с IOStalled/необследованными owners,
// считая отсутствие доказанного тома блокировкой всех файловых ресурсов.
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

// Submit под ctx выбирает owner роли role, проверяет 1..16 resources и frame.
// RequestID frame должен быть нулём: Pool назначает уникальный ID и роль.
// Возвращает PoolTicket/Future либо ошибку допуска/протокола/очереди/выхода;
// Viewport пробует два слота при Busy/IOStalled. Payload копируется при принятии;
// caller обязан потреблять события и терминальный исход, Cancel не заменяет Wait.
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

// SubmitTo под ctx адресует ровно workerID 1..4 с ожидаемой generation,
// resources и frame с нулевым RequestID. Возвращает ticket либо protocol/stale/
// resource/queue ошибку; старую file capability автоматически в новый процесс
// не переносит. Payload копируется, Future требует drain/терминального исхода.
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

// submitLocked проверяет resource class/объём ключей, назначает RequestID
// и передаёт копию payload выбранному generation под удерживаемым mutex.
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

// Snapshots возвращает согласованные копии состояний четырёх supervisors,
// включая независимые списки Resources. Порядок: Bulk, Viewport, Viewport, State.
// Ready/Alive/WaitConfirmed различаются; метод не выполняет I/O и не ждёт startup.
func (p *Pool) Snapshots() [4]SupervisorSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out [4]SupervisorSnapshot
	for i, slot := range p.slots {
		out[i] = slot.supervisor.Snapshot()
	}
	return out
}

// SlotGeneration возвращает opaque поколение слота workerID 1..4 либо ошибку.
// Значение используется с Wait/ConfirmInspection/RestartSlot; старый handle не
// переводится в новое поколение автоматически. Метод не выполняет I/O.
func (p *Pool) SlotGeneration(workerID uint8) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if workerID < 1 || workerID > 4 {
		return 0, ErrProtocol
	}
	return p.slots[workerID-1].generation, nil
}

// Stop однократно запрашивает завершение всех четырёх owners без ожидания.
// Параметров/результата нет; новые работы запрещаются, ресурсы остаются до Wait.
func (p *Pool) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, slot := range p.slots {
		slot.supervisor.Stop()
	}
}

// Wait принимает обязательный ctx срока ожидания и ждёт каждого owner.
// Возвращает объединённые ошибки ожидания/IOStalled либо nil подтверждённого
// завершения, затем снимает только допустимые held admissions. Ненулевой исход
// не разрешает уничтожать живой owner или объявлять спорный Save отменённым.
func (p *Pool) Wait(ctx context.Context) error {
	defer p.CollectExitedAdmissions()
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

// StopWorker принимает workerID 1..4 и точную generation. Возвращает
// ErrProtocol/ErrStaleReply либо nil запроса Stop одного owner; не ждёт
// физического выхода и не разрешает перенести его handles на другой slot.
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

// WaitWorker под обязательным ctx ждёт physical generation workerID 1..4.
// Возвращает ошибку bindings/контекста/IOStalled либо nil подтверждённого Wait.
// По завершении собирает допустимые admissions; после ошибки данные owner
// не удаляются и новый процесс не запускается автоматически.
func (p *Pool) WaitWorker(ctx context.Context, workerID uint8, generation uint64) error {
	defer p.CollectExitedAdmissions()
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

// RecoverReadOnly обследует завершившихся readonly owners, не State/Bulk.
// ctx задаёт срок физического Wait; executable — проверенный worker executable.
// Возвращает маску перезапущенных слотов (bit workerID-1) и ошибку. Новый owner
// появляется только после Wait/ConfirmInspection; старые opaque handles устарели.
// Данные пользовательских/служебных файлов не удаляются и не перезаписываются.
func (p *Pool) RecoverReadOnly(ctx context.Context, executable string) (uint8, error) {
	p.readonlyRecovery.Lock()
	defer p.readonlyRecovery.Unlock()
	var restarted uint8
	for _, id := range []uint8{2, 3} {
		state := p.Snapshots()[id-1]
		if state.Alive && !state.Stalled && !state.IO.ResourceBlocked && state.IO.CancelledAt.IsZero() {
			continue
		}
		generation, err := p.SlotGeneration(id)
		if err != nil {
			return restarted, err
		}
		// Readonly owner не мог публиковать пользовательские bytes. При fence
		// прекращаем и физически ждём его, не ожидая новых запрещённых RPC.
		if state.Alive {
			if err = p.StopWorker(id, generation); err != nil {
				return restarted, err
			}
		}
		if err = p.WaitWorker(ctx, id, generation); err != nil {
			return restarted, errors.Join(ErrResourceBlocked, err)
		}
		state = p.Snapshots()[id-1]
		if state.Alive || !state.WaitConfirmed {
			return restarted, ErrResourceBlocked
		}
		if err = p.ConfirmInspection(id, generation); err != nil {
			return restarted, err
		}
		if err = p.RestartSlot(id, generation, executable, DefaultIOPolicy()); err != nil {
			return restarted, err
		}
		restarted |= 1 << (id - 1)
	}
	return restarted, nil
}
