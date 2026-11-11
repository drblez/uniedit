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
	// ErrNoMemory — недостаточно подтверждённого бюджета памяти.
	ErrNoMemory = errors.New("недостаточно подтверждённого бюджета памяти")
	// ErrUnproven — верхняя оценка пиковой памяти не доказана.
	ErrUnproven = errors.New("верхняя оценка пиковой памяти не доказана")
	// ErrStaleMemory — нет актуального измерения памяти.
	ErrStaleMemory = errors.New("нет актуального измерения памяти")
	// ErrBudgetOverflow — переполнение ресурсной оценки.
	ErrBudgetOverflow = errors.New("переполнение ресурсной оценки")
	// ErrBusy — ресурс или очередь заняты.
	ErrBusy = errors.New("ресурс или очередь заняты")
	// ErrInvalidBudget — недопустимая ресурсная политика.
	ErrInvalidBudget = errors.New("недопустимая ресурсная политика")
)

// Role задаёт ограниченную физическую роль worker: Bulk для фоновых
// преобразований, Viewport для интерактивного чтения, State для WAL/сохранения.
type Role string

// BulkRole/ViewportRole/StateRole задают классы работ. BulkWorkers=1,
// ViewportWorkers=2, StateWorkers=1 ограничивают всю process group четырьмя
// children; QueueCapacity=4 — pending порции, MaxPayloadBytes=256 КиБ — кадр,
// а не предел файла, строки, истории или числа результатов.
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

// MemoryProfile различает Browsing (Browse с общим RSS ceiling) и Editing
// (Edit с дополнительным peak без универсального file-size cap).
type MemoryProfile string

// Browsing учитывает ограничение BrowseRSSBytes при выборе режима; Editing
// использует доступный ресурс ОС и MemoryLimitBytes без предела документа.
const (
	Browsing MemoryProfile = "Browse"
	Editing  MemoryProfile = "Edit"
)

// BufferChoice выбирает FullBuffer (весь native текст) или WindowedBuffer
// (рабочее окно одного root); логическая область действий от выбора не меняется.
type BufferChoice string

// FullBuffer отображает весь root; WindowedBuffer — часть того же root/history.
const (
	FullBuffer     BufferChoice = "Full"
	WindowedBuffer BufferChoice = "Windowed"
)

// PeakEstimate задаёт верхний дополнительный RAM peak в байтах до аллокаций.
// Known подтверждает доказанность; NativeText/NativeStyles/LineIndexes/Layout
// учитывают native представление, Decode — декодирование, Snapshots/History —
// временные модели, GoBuffers/Queues — transport/Go контейнеры, OtherWorkers —
// дополнительную память children. Bytes складывает все поля checked-арифметикой.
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

// Bytes checked-арифметикой суммирует все поля peak в байтах и 1024 байта
// служебного запаса. Возвращает ErrUnproven для Known=false, ErrBudgetOverflow
// при переполнении либо полный дополнительный peak; память не выделяет.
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

// MemorySnapshot содержит AvailableBytes безопасно доступной RAM ОС, RSSBytes
// суммы GUI+четырёх children и ObservedAt начала измерения. Снимок служит только
// для выбора режима отображения и размера порции, а не для допуска операции.
type MemorySnapshot struct {
	AvailableBytes uint64
	RSSBytes       uint64
	ObservedAt     time.Time
}

// DefaultMemoryLimit — предел памяти редактора по умолчанию: 4 ГиБ.
const DefaultMemoryLimit = 4 << 30

// BudgetConfig задаёт MemoryLimitBytes предела памяти редактора (ноль — без
// собственного предела, только свободная память ОС), OSReserveBytes резерва
// системы, PriorityReserveBytes для интерактивных/State работ и BrowseRSSBytes
// ceiling суммы RSS+claims+peak. Пределы выбирают режим Full/Windowed и размер
// порции; операцию они не отклоняют.
type BudgetConfig struct {
	// MemoryLimitBytes ограничивает сумму RSS процессов редактора, действующих
	// резервов и нового peak, при которой ещё выбираются Full и полная порция.
	// Сверх предела документ правится и просматривается по частям (Windowed).
	MemoryLimitBytes uint64
	// MaxAllocationBytes ограничивает один дополнительный peak, при котором ещё
	// выбираются Full и полная порция; ноль — без отдельного предела.
	MaxAllocationBytes   uint64
	OSReserveBytes       uint64
	PriorityReserveBytes uint64
	BrowseRSSBytes       uint64
}

// DefaultBudget возвращает политику по умолчанию: предел памяти редактора
// DefaultMemoryLimit, OS reserve 64 МиБ, priority reserve 24 МиБ и Browse RSS≤512 МиБ.
// Предел применяется вместе со свободной памятью ОС: действует меньший из них.
func DefaultBudget() BudgetConfig {
	return BudgetConfig{MemoryLimitBytes: DefaultMemoryLimit, OSReserveBytes: 64 << 20, PriorityReserveBytes: 24 << 20, BrowseRSSBytes: 512 << 20}
}

// claim удерживает bytes дополнительного peak и grantedAt для Allocated снимка.
type claim struct {
	bytes     uint64
	grantedAt time.Time
}

// BudgetStats содержит Pending число ещё действующих claims и ReservedBytes
// их сумму. Метаданные не заменяют новое измерение фактического RSS ОС.
type BudgetStats struct {
	Pending       int
	ReservedBytes uint64
}

// MemoryGovernor под mu учитывает config, последний memory snapshot,
// pending claims и reserved сумму. nextID монотонен; никакой горутины
// измерения/выделения памяти governor сам не запускает.
type MemoryGovernor struct {
	mu       sync.Mutex
	config   BudgetConfig
	memory   MemorySnapshot
	pending  map[uint64]claim
	reserved uint64
	nextID   uint64
}

// NewMemoryGovernor принимает config с BrowseRSSBytes>0,≤512 МиБ. Возвращает
// пустой governor либо ErrInvalidBudget.
func NewMemoryGovernor(config BudgetConfig) (*MemoryGovernor, error) {
	if config.BrowseRSSBytes == 0 || config.BrowseRSSBytes > 512<<20 {
		return nil, ErrInvalidBudget
	}
	return &MemoryGovernor{config: config, pending: make(map[uint64]claim), nextID: 1}, nil
}

// UpdateMemory принимает snapshot с ненулевыми RSS/ObservedAt и неубывающим
// временем. Возвращает ErrStaleMemory при нарушении, иначе nil после замены
// снимка под mutex.
func (governor *MemoryGovernor) UpdateMemory(snapshot MemorySnapshot) error {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	return governor.updateMemory(snapshot)
}

// updateMemory проверяет и заменяет снимок под уже удерживаемым mutex governor.
func (governor *MemoryGovernor) updateMemory(snapshot MemorySnapshot) error {
	if snapshot.ObservedAt.IsZero() || snapshot.RSSBytes == 0 || snapshot.ObservedAt.Before(governor.memory.ObservedAt) {
		return ErrStaleMemory
	}
	governor.memory = snapshot
	return nil
}

// Reserve учитывает дополнительный peak операции и всегда выдаёт lease. По решению
// владельца продукта операции редактора и просмотра не отклоняются допуском по
// памяти: ни возраст снимка, ни число claims, ни расчётный бюджет не дают отказа.
// Учтённый резерв уменьшает бюджет, по которому ChooseBuffer и ReserveChunk
// выбирают режим и размер порции. Ошибка возможна только при неверных role или
// profile и при отмене ctx. Оценка с Known=false учитывается как служебный запас.
func (governor *MemoryGovernor) Reserve(ctx context.Context, role Role, profile MemoryProfile, peak PeakEstimate, now time.Time) (*MemoryLease, error) {
	if ctx == nil || (role != BulkRole && role != ViewportRole && role != StateRole) || (profile != Browsing && profile != Editing) {
		return nil, ErrInvalidBudget
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bytes, err := peak.Bytes()
	if err != nil {
		// Недоказанная или переполненная оценка учитывается служебным запасом:
		// она влияет только на выбор режима, не на право выполнить операцию.
		bytes = 1024
	}
	governor.mu.Lock()
	defer governor.mu.Unlock()
	id := governor.nextID
	governor.nextID++
	// Сумма насыщается: учёт не может переполниться и превратиться в отказ.
	added := min(bytes, math.MaxUint64-governor.reserved)
	governor.pending[id] = claim{bytes: added, grantedAt: now}
	governor.reserved += added
	return &MemoryLease{owner: governor, id: id}, nil
}

// fits сообщает, помещается ли peak в предел памяти редактора и в свободную
// память последнего снимка с учётом резерва ОС, действующих claims, приоритетного
// запаса Bulk и ceiling Browse. Без снимка и при недоказанной оценке возвращает
// false: выбирается экономный вариант.
func (governor *MemoryGovernor) fits(role Role, profile MemoryProfile, peak PeakEstimate) bool {
	bytes, err := peak.Bytes()
	if err != nil {
		return false
	}
	governor.mu.Lock()
	defer governor.mu.Unlock()
	if governor.config.MaxAllocationBytes != 0 && bytes > governor.config.MaxAllocationBytes {
		return false
	}
	memory := governor.memory
	if memory.ObservedAt.IsZero() {
		return false
	}
	if limit := governor.config.MemoryLimitBytes; limit != 0 {
		used := memory.RSSBytes
		for _, part := range []uint64{governor.reserved, bytes} {
			if part > limit || used > limit-part {
				return false
			}
			used += part
		}
	}
	available := memory.AvailableBytes
	reserves := []uint64{governor.config.OSReserveBytes, governor.reserved}
	if role == BulkRole {
		reserves = append(reserves, governor.config.PriorityReserveBytes)
	}
	for _, reserve := range reserves {
		if reserve > available {
			return false
		}
		available -= reserve
	}
	if bytes > available {
		return false
	}
	if profile == Browsing {
		ceiling := governor.config.BrowseRSSBytes
		if memory.RSSBytes > ceiling || governor.reserved > ceiling-memory.RSSBytes || bytes > ceiling-memory.RSSBytes-governor.reserved {
			return false
		}
	}
	return true
}

// ChooseBuffer выбирает FullBuffer, если full помещается в бюджет последнего
// снимка, иначе WindowedBuffer, и выдаёт lease выбранного peak. Выбор не
// отклоняет операцию: при недостатке бюджета документ показывается окном.
// Ошибка возможна только при отмене ctx; размер файла не ограничен.
func (governor *MemoryGovernor) ChooseBuffer(ctx context.Context, profile MemoryProfile, full, window PeakEstimate, now time.Time) (BufferChoice, *MemoryLease, error) {
	choice, role, peak := WindowedBuffer, ViewportRole, window
	if governor.fits(BulkRole, profile, full) {
		choice, role, peak = FullBuffer, BulkRole, full
	}
	lease, err := governor.Reserve(ctx, role, profile, peak, now)
	if err != nil {
		return "", nil, err
	}
	return choice, lease, nil
}

// Stats возвращает согласованные Pending (claims) и ReservedBytes суммарного
// дополнительного peak. Не является новым измерением RSS или доступной RAM ОС.
func (governor *MemoryGovernor) Stats() BudgetStats {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	return BudgetStats{Pending: len(governor.pending), ReservedBytes: governor.reserved}
}

// ReserveChunk уменьшает только рабочую порцию, пока она не помещается в бюджет
// последнего снимка, но не меньше одного входного байта. Без снимка порция не
// уменьшается: неизвестный бюджет не должен превращать обработку в побайтную.
// Порция выдаётся всегда: повторение порций не ограничивает общий объём
// документа. bytesPerInput включает все временные копии/декодирование.
func (governor *MemoryGovernor) ReserveChunk(ctx context.Context, role Role, profile MemoryProfile, requested, bytesPerInput uint64, fixed PeakEstimate, now time.Time) (uint32, *MemoryLease, error) {
	if requested == 0 || bytesPerInput == 0 {
		return 0, nil, ErrInvalidBudget
	}
	size := min(requested, uint64(MaxPayloadBytes))
	governor.mu.Lock()
	measured := !governor.memory.ObservedAt.IsZero()
	governor.mu.Unlock()
	peak := fixed
	for {
		if size > (math.MaxUint64-fixed.GoBuffers)/bytesPerInput {
			return 0, nil, ErrBudgetOverflow
		}
		peak = fixed
		peak.GoBuffers += size * bytesPerInput
		if size == 1 || !measured || governor.fits(role, profile, peak) {
			break
		}
		size /= 2
	}
	lease, err := governor.Reserve(ctx, role, profile, peak, now)
	if err != nil {
		return 0, nil, err
	}
	return uint32(size), lease, nil
}

// MemoryLease удерживает claim id в owner governor. Caller либо отменяет
// неиспользованный резерв Release, либо подтверждает Allocated новым снимком.
// Живой неизвестный physical owner удерживает lease до Wait, не до Cancel.
type MemoryLease struct {
	owner *MemoryGovernor
	id    uint64
}

// Allocated снимает резерв после аллокации и принимает snapshot как новый снимок,
// если он не старше текущего. Устаревший snapshot не отклоняет операцию: резерв
// всё равно снимается, снимок governor остаётся прежним. Всегда возвращает nil.
func (lease *MemoryLease) Allocated(snapshot MemorySnapshot) error {
	governor := lease.owner
	governor.mu.Lock()
	defer governor.mu.Unlock()
	claim, exists := governor.pending[lease.id]
	if !exists {
		return nil
	}
	_ = governor.updateMemory(snapshot) // Устаревший снимок не меняет текущий и не отклоняет операцию.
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

// SetMemoryLimit задаёт предел памяти редактора, при котором ещё выбираются Full
// и полная порция; ноль оставляет только свободную память ОС. Уже выданные leases
// сохраняют учёт до Release. Метод не отклоняет операции и не ограничивает размер
// документа.
func (governor *MemoryGovernor) SetMemoryLimit(bytes uint64) {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	governor.config.MemoryLimitBytes = bytes
}

// SetMaxAllocation задаёт предел одного дополнительного peak, при котором ещё
// выбираются Full и полная порция; ноль снимает отдельный предел. Метод не
// отклоняет операции.
func (governor *MemoryGovernor) SetMaxAllocation(bytes uint64) {
	governor.mu.Lock()
	defer governor.mu.Unlock()
	governor.config.MaxAllocationBytes = bytes
}
