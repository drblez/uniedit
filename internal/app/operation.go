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

// Kind — закрытый вид пользовательской операции. Произвольная строка
// недопустима для диагностики; Valid проверяет принадлежность набору.
type Kind string

// Open открывает файл; Search ищет; Filter меняет видимость; Export пишет
// результат; Edit правит root; Save публикует файл; Format форматирует;
// Shutdown закрывает приложение; Index строит индекс; Highlight готовит стили.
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

// Valid возвращает true только для поддержанного вида kind пользовательской операции.
func (kind Kind) Valid() bool {
	switch kind {
	case Open, Search, Filter, Export, Edit, Save, Format, Shutdown, Index, Highlight:
		return true
	default:
		return false
	}
}

// State — фаза операции. Queued ожидает запуска, Running выполняет шаги,
// Finalizing освобождает owners. Completed означает полный успех, Cancelled —
// отмену до публикации, Incomplete — неполный результат, Failed — отказ.
type State string

// Queued ожидает Start, Running выполняет шаги, Finalizing освобождает owners;
// Completed полный успех, Cancelled отмена до эффекта, Incomplete неполнота,
// Failed отказ. Терминальный enum сам по себе не снимает pending ownership.
const (
	Queued     State = "Queued"
	Running    State = "Running"
	Finalizing State = "Finalizing"
	Completed  State = "Completed"
	Cancelled  State = "Cancelled"
	Incomplete State = "Incomplete"
	Failed     State = "Failed"
)

// Terminal сообщает, завершён ли state исходом Completed/Cancelled/Incomplete/Failed.
// Finalizing не является терминальным: освобождение ресурсов ещё продолжается.
func (state State) Terminal() bool {
	return state == Completed || state == Cancelled || state == Incomplete || state == Failed
}

// Progress содержит монотонные ProcessedBytes (байты), ProcessedLines
// (обработанные строки), Matches (совпадения) и TotalBytes с флагом известности.
// ProcessedBytes не превышает известный TotalBytes; SetProgress проверяет это.
type Progress struct {
	ProcessedBytes uint64
	ProcessedLines uint64
	Matches        uint64
	TotalBytes     document.Count
}

// ResourcePolicy ограничивает отдельные шаги, не полный объём документа.
// FileCallBudget/RegexpCallBudget/CancelBudget — положительные длительности;
// QueueCapacity и MaxProcesses — 1..4; FrameBytes — 1..256 КиБ;
// WALFrameBytes — 1..1 МиБ. CancelBudget не больше секунды.
type ResourcePolicy struct {
	FileCallBudget   time.Duration
	RegexpCallBudget time.Duration
	CancelBudget     time.Duration
	QueueCapacity    uint8
	MaxProcesses     uint8
	FrameBytes       uint32
	WALFrameBytes    uint32
}

// DefaultResourcePolicy возвращает независимую копию политики: I/O 2 с, regexp
// 30 с на вызов, Cancel 1 с, четыре процесса/очереди, кадры 256 КиБ и WAL 1 МиБ.
func DefaultResourcePolicy() ResourcePolicy {
	return ResourcePolicy{FileCallBudget: 2 * time.Second, RegexpCallBudget: 30 * time.Second,
		CancelBudget: time.Second, QueueCapacity: 4, MaxProcesses: 4, FrameBytes: 256 << 10, WALFrameBytes: 1 << 20}
}

// Validate проверяет положительные сроки policy и верхние границы процессов,
// очереди и кадров. Возвращает ErrInvalid при нарушении, иначе nil; I/O не выполняет.
func (policy ResourcePolicy) Validate() error {
	if policy.FileCallBudget <= 0 || policy.RegexpCallBudget <= 0 || policy.CancelBudget <= 0 || policy.CancelBudget > time.Second ||
		policy.QueueCapacity == 0 || policy.QueueCapacity > 4 || policy.MaxProcesses == 0 || policy.MaxProcesses > 4 ||
		policy.FrameBytes == 0 || policy.FrameBytes > 256<<10 || policy.WALFrameBytes == 0 || policy.WALFrameBytes > 1<<20 {
		return ErrInvalid
	}
	return nil
}

// CheckpointRef ссылается на версионируемый manifest, не произвольный путь.
// ID/Generation ненулевые, ExpectedRevision совпадает с ожидаемой ревизией
// операции; ProcessedBytes — неубывающая позиция устойчивого префикса в байтах.
type CheckpointRef struct {
	ID               uint64
	Generation       uint64
	ExpectedRevision document.Revision
	ProcessedBytes   uint64
}

// OperationSnapshot — копия наблюдаемого состояния. ID/Kind определяют операцию,
// ExpectedRevision — версию входа, State/Progress — ход работы. Published означает
// совершившийся внешний эффект; CancelRequested — запрос ещё не завершённой отмены.
// PendingHandles сохраняет owners до успешного release/Wait. ResourcePolicy
// содержит пределы шагов, Checkpoint — необязательную копию устойчивой границы,
// Error — итоговую причину; произвольный Error() напрямую не журналируется.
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

// resource связывает числовой handle с release callback его физического владельца.
type resource struct {
	handle  uint64
	release func(context.Context) error
}

// Operation не запускает горутин/таймеров. Владелец очереди вызывает Check
// с управляемыми часами и подтверждает реальный исход через Finish.
type Operation struct {
	// mu защищает snapshot/owned; ctx/cancel передают причину отмены.
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelCauseFunc
	// deadline — абсолютный срок для Check; ноль отключает общий срок владельца.
	deadline time.Time
	// snapshot — состояние, owned — handles и callbacks ещё не освобождённых ресурсов.
	snapshot OperationSnapshot
	owned    map[uint64]func(context.Context) error
}

// NewOperation создаёт Queued операцию: parent задаёт отмену, id ненулевой,
// kind поддержанный, expected — ожидаемая ревизия, deadline — абсолютный срок
// или ноль без срока. Возвращает владельца контекста/ресурсов либо ErrInvalid.
// Таймеры и горутины не создаёт; владелец вызывает Check и Finish.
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

// Context возвращает заимствованный контекст операции с operation ID.
// Его отменяют Cancel/Check/Finish; вызывающий не получает отдельный cancel.
func (op *Operation) Context() context.Context { return op.ctx }

// Start переводит Queued в Running. Возвращает причину отмены контекста
// или ErrInvalid для другого состояния; при отказе перехода нет.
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

// Cancel запрашивает отмену незавершённой операции через её контекст.
// Результата не возвращает, физический выход/освобождение подтверждает Finish.
func (op *Operation) Cancel() {
	op.mu.Lock()
	defer op.mu.Unlock()
	if !op.snapshot.State.Terminal() {
		op.cancel(context.Canceled)
	}
}

// Check принимает текущее абсолютное время now, проверяет отмену и deadline.
// Возвращает ErrTerminal при завершении/Finalizing, причину отмены,
// DeadlineExceeded с запросом отмены по сроку либо nil; фоновых часов нет.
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

// MarkPublished фиксирует уже совершившийся внешний эффект в Running.
// Возвращает ErrInvalid при другом состоянии, иначе nil. Не разрешает новое I/O
// после Cancel и запрещает последующему Finish объявить исход Cancelled.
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

// SetProgress принимает progress с неубывающими счётчиками и проверенным TotalBytes.
// Возвращает ошибку отмены или ErrInvalid вне Running/при уменьшении/переполнении
// общего объёма; успешный nil означает атомарное обновление снимка.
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

// SetResourcePolicy устанавливает проверенную policy только в Queued.
// Возвращает ErrInvalid при неверных границах/состоянии, иначе nil.
func (op *Operation) SetResourcePolicy(policy ResourcePolicy) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.snapshot.State != Queued || policy.Validate() != nil {
		return ErrInvalid
	}
	op.snapshot.ResourcePolicy = policy
	return nil
}

// SetCheckpoint копирует checkpoint с ненулевыми ID/Generation, текущей
// ExpectedRevision и неубывающим ProcessedBytes. Возвращает ошибку отмены либо
// ErrInvalid вне Running/при неверных bindings; nil подтверждает только ссылку.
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

// Own принимает ненулевой уникальный handle и callback release его владельца.
// Callback вызывается Finish с контекстом завершения; при ошибке владение остаётся.
// Возвращает ErrInvalid при дубле/nil callback/завершении, иначе nil.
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

// Finish принимает отдельный ctx освобождения, терминальный outcome и cause.
// Проверяет допустимость исхода, затем вызывает owned callbacks по handle вне
// mutex. Возвращает итоговую причину либо ошибку перехода; ошибки освобождения
// превращают исход в Failed и сохраняют handles до ConfirmReleased.
// Опубликованный эффект нельзя объявить Cancelled; повторный Finish отвергается.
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
// ConfirmReleased принимает owned handle после внешнего подтверждённого Wait.
// Возвращает ErrInvalid, если op ещё не терминален или handle не принадлежит op,
// иначе nil и удаляет его из owned. Callback повторно не вызывает.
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

// CanDispose возвращает true после терминального исхода и освобождения всех
// owned handles. Одна отмена контекста не разрешает уничтожение владельца.
func (op *Operation) CanDispose() bool {
	op.mu.Lock()
	defer op.mu.Unlock()
	return op.snapshot.State.Terminal() && len(op.owned) == 0
}

// Snapshot возвращает согласованную копию состояния с отдельными checkpoint
// и списком PendingHandles в порядке возрастания. Вызывающий владеет копиями;
// ошибка результата может ссылаться на исходный объект cause.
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
