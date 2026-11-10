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
// (Edit с дополнительным подтверждённым peak без универсального file-size cap).
type MemoryProfile string

// Browsing включает ограничение BrowseRSSBytes; Editing использует безопасный
// ресурс ОС и MaxAllocationBytes без искусственного предела документа.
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
// суммы GUI+четырёх children и ObservedAt начала измерения. Только реальные
// неубывающие снимки допускают новые аллокации, freshness проверяется отдельно.
type MemorySnapshot struct {
	AvailableBytes uint64
	RSSBytes       uint64
	ObservedAt     time.Time
}

// BudgetConfig задаёт MaxAllocationBytes одного дополнительного peak (ноль —
// политика ОС), OSReserveBytes резерва системы, PriorityReserveBytes для
// интерактивных/State работ, BrowseRSSBytes ceiling суммы RSS+claims+peak,
// MaxSnapshotAge свежести измерения и MaxPending числа ещё не подтверждённых claims.
// Байтные пределы не являются ограничением размера дискового документа.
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

// DefaultBudget возвращает независимую политику: OS reserve 64 МиБ, priority
// reserve 24 МиБ, Browse RSS≤512 МиБ, возраст снимка≤250 мс и до 32 claims.
// MaxAllocationBytes=0 использует безопасный доступный ресурс ОС, не размер файла.
func DefaultBudget() BudgetConfig {
	return BudgetConfig{OSReserveBytes: 64 << 20, PriorityReserveBytes: 24 << 20,
		BrowseRSSBytes: 512 << 20, MaxSnapshotAge: 250 * time.Millisecond, MaxPending: 32}
}

// claim удерживает bytes дополнительного peak и grantedAt для свежего Allocated снимка.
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

// NewMemoryGovernor принимает config со SnapshotAge>0 и ≤2 с,
// MaxPending 1..32 и BrowseRSSBytes>0,≤512 МиБ. Возвращает пустой governor
// либо ErrInvalidBudget; до Reserve требуется настоящее UpdateMemory измерение.
func NewMemoryGovernor(config BudgetConfig) (*MemoryGovernor, error) {
	if config.MaxSnapshotAge <= 0 || config.MaxSnapshotAge > 2*time.Second || config.MaxPending < 1 || config.MaxPending > 32 ||
		config.BrowseRSSBytes == 0 || config.BrowseRSSBytes > 512<<20 {
		return nil, ErrInvalidBudget
	}
	return &MemoryGovernor{config: config, pending: make(map[uint64]claim), nextID: 1}, nil
}

// UpdateMemory принимает snapshot с ненулевыми RSS/ObservedAt и неубывающим
// временем. Возвращает ErrStaleMemory при нарушении, иначе nil после замены
// снимка под mutex; freshness относительно текущего now проверяется Reserve.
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

// Reserve принимает доказанную оценку дополнительных, ещё не сделанных аллокаций.
// В ней нет размера файла: Full строится порциями с новой оценкой перед каждой.
// Reserve принимает ctx, role Bulk/Viewport/State, profile Browse/Edit,
// доказанный дополнительный peak и текущее now. Возвращает owned MemoryLease
// либо ошибку параметров/отмены/неизвестной оценки/устаревшего снимка/RAM/
// очереди/overflow. Резерв учитывает ОС, действующие claims и приоритеты;
// Browse дополнительно ограничивает совокупные RSS+claims+peak. Память
// caller выделяет лишь после успеха и удерживает lease до Allocated/Release.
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

// ChooseBuffer под ctx и profile пробует full в Bulk, затем window в Viewport
// при ErrNoMemory/ErrUnproven. now задаёт freshness снимка. Возвращает выбор
// FullBuffer/WindowedBuffer, owned lease и nil либо ошибку без выбора.
// Старое измерение/отмена не скрываются попыткой fallback; размер файла не ограничен.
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

// Stats возвращает согласованные Pending (claims) и ReservedBytes суммарного
// дополнительного peak. Не является новым измерением RSS или доступной RAM ОС.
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

// MemoryLease удерживает claim id в owner governor. Caller либо отменяет
// неиспользованный резерв Release, либо подтверждает Allocated новым снимком.
// Живой неизвестный physical owner удерживает lease до Wait, не до Cancel.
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
