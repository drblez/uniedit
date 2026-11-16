package worker

import (
	"errors"
	"sync"
	"time"
)

// ErrIOTimedOut — истёк заданный пользователем срок вызова регулярного выражения.
var ErrIOTimedOut = errors.New("истёк срок вызова регулярного выражения")

// IOPolicy задаёт FileBudget файлового шага и запуска процесса, RegexpBudget
// вычислительного вызова, CancelGrace до Kill, CancelBudget до IOStalled,
// PollInterval между проверками. FileBudget не отменяет операцию, а только
// помечает её как долгую (IOSnapshot.Overdue): срок по часам не отличает
// зависший вызов от процесса, которому не досталось процессорного времени, и
// при загруженном процессоре отменял исправные операции. Отмену запрашивает
// пользователь. Все значения — time.Duration; Validate проверяет границы.
type IOPolicy struct{ FileBudget, RegexpBudget, CancelGrace, CancelBudget, PollInterval time.Duration }

// DefaultIOPolicy возвращает копию сроков: FileBudget 2 с до признака долгой
// операции, RegexpBudget 30 с на вычисление, CancelGrace 250 мс до Kill,
// CancelBudget 1 с до IOStalled и PollInterval 50 мс. Общего срока поиска здесь нет.
func DefaultIOPolicy() IOPolicy {
	return IOPolicy{FileBudget: 2 * time.Second, RegexpBudget: 30 * time.Second, CancelGrace: 250 * time.Millisecond, CancelBudget: time.Second, PollInterval: 50 * time.Millisecond}
}

// Validate проверяет положительные сроки p, CancelGrace≤250 мс,
// CancelGrace<CancelBudget≤1 с и PollInterval≤50 мс. Возвращает ErrInvalidBudget
// при нарушении, иначе nil; не запускает таймеров и не обращается к процессам.
func (p IOPolicy) Validate() error {
	if p.FileBudget <= 0 || p.RegexpBudget <= 0 || p.CancelGrace <= 0 || p.CancelGrace > 250*time.Millisecond || p.CancelBudget <= p.CancelGrace || p.CancelBudget > time.Second || p.PollInterval <= 0 || p.PollInterval > 50*time.Millisecond {
		return ErrInvalidBudget
	}
	return nil
}

// MonitorPhase — фаза одного запроса: Idle до Start, Running во время шагов,
// Cancelling после Cancel, Killing после Kill, Stalled без подтверждённого Wait,
// Exited после Wait, Completed после терминального ответа без активного шага.
type MonitorPhase string

// IdlePhase до запроса, RunningPhase исполняет permits, CancellingPhase
// ждёт grace, KillingPhase ждёт Wait после Kill, StalledPhase сохраняет
// неизвестного owner, ExitedPhase подтверждает Wait, CompletedPhase — ответ запроса.
const (
	IdlePhase       MonitorPhase = "Idle"
	RunningPhase    MonitorPhase = "Running"
	CancellingPhase MonitorPhase = "Cancelling"
	KillingPhase    MonitorPhase = "Killing"
	StalledPhase    MonitorPhase = "IOStalled"
	ExitedPhase     MonitorPhase = "Exited"
	CompletedPhase  MonitorPhase = "Completed"
)

// ControlAction задаёт owner действие: CancelAction посылает Cancel, KillAction
// требует Kill, StalledAction объявляет непроверенный выход/удержание ресурса.
// Ни одно значение само по себе не подтверждает физическое завершение.
type ControlAction string

// CancelAction посылает отмену, KillAction запрашивает физическую остановку,
// StalledAction сообщает неподтверждённый выход; ни один не подменяет Wait.
const (
	CancelAction  ControlAction = "Cancel"
	KillAction    ControlAction = "Kill"
	StalledAction ControlAction = "IOStalled"
)

// IOSnapshot — копия monitor state: OperationID/RequestID/StepID задают binding,
// Kind — разрешённый вид active шага, Phase — фазу, Deadline/CancelledAt — часы.
// Backpressured означает ожидание output кредита, Active — исполняемый permit,
// KillRequested — запрос сигнала, ResourceBlocked — запрет новых обращений.
// PublicationPermitted/Confirmed и DurabilityConfirmed различают разрешение,
// фактический эффект и Sync; Outcome не подменяет эти независимые доказательства.
// Overdue — текущий шаг или запуск идёт дольше FileBudget; операция продолжается.
type IOSnapshot struct {
	Backpressured, Overdue                                                                                  bool
	Phase                                                                                                   MonitorPhase
	OperationID, RequestID, StepID                                                                          uint64
	Kind                                                                                                    string
	Deadline, CancelledAt                                                                                   time.Time
	Active, KillRequested, ResourceBlocked, PublicationPermitted, PublicationConfirmed, DurabilityConfirmed bool
	Outcome                                                                                                 string
}

// IOMonitor — потокобезопасный автомат без собственных таймеров/процессов.
// mu защищает policy/state/lastNow; ambiguousWrite запоминает спорный
// Write/Sync/Close, wasStalled не позволяет поздним ответом снять необходимость
// обследования. Физические действия и подтверждения принадлежат Supervisor.
type IOMonitor struct {
	mu                         sync.Mutex
	policy                     IOPolicy
	state                      IOSnapshot
	lastNow                    time.Time
	ambiguousWrite, wasStalled bool
}

// NewIOMonitor принимает проверяемую policy и возвращает Idle monitor
// либо ErrInvalidBudget. Monitor не запускает goroutines/timers: owner передаёт
// монотонное время в Start/Begin/End/Tick и физические исходы отдельно.
func NewIOMonitor(policy IOPolicy) (*IOMonitor, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	return &IOMonitor{policy: policy, state: IOSnapshot{Phase: IdlePhase}}, nil
}

// Start принимает ненулевые operation/request и ненулевое now, переводит Idle
// в Running со сроком первого шага now+FileBudget. Возвращает ErrProtocol
// при неверных bindings/повторном запуске, иначе nil; процесс не запускает.
func (m *IOMonitor) Start(operation, request uint64, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Phase != IdlePhase || operation == 0 || request == 0 || now.IsZero() {
		return ErrProtocol
	}
	m.state = IOSnapshot{Phase: RunningPhase, OperationID: operation, RequestID: request, Deadline: now.Add(m.policy.FileBudget)}
	m.lastNow = now
	return nil
}

// matches сравнивает пару operation/request с единственным активным binding под mu.
func (m *IOMonitor) matches(operation, request uint64) bool {
	return operation == m.state.OperationID && request == m.state.RequestID
}

// carryOwnedPublication вызывается Supervisor для той же Save/Export capability.
// Evidence получена из разрешённых EndIO либо полной проверки прежней публикации
// экспорта; пользовательский запрос её не задаёт. Сроки/syscall не переносятся.
func (m *IOMonitor) carryOwnedPublication(previous IOSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Phase != RunningPhase || m.state.Active || m.state.StepID != 0 || previous.OperationID != m.state.OperationID || previous.PublicationConfirmed && !previous.PublicationPermitted || previous.DurabilityConfirmed && !previous.PublicationConfirmed {
		return ErrProtocol
	}
	m.state.PublicationPermitted = previous.PublicationPermitted
	m.state.PublicationConfirmed = previous.PublicationConfirmed
	m.state.DurabilityConfirmed = previous.DurabilityConfirmed
	return nil
}

// confirmInspectedExportPublication принимает только проверенный Supervisor ответ
// полного stat/identity/SHA обследования той же export capability после restart.
// Без фактических I/O шагов/при неопределённом прежнем вызове подтверждение запрещено.
func (m *IOMonitor) confirmInspectedExportPublication(operation, request uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matches(operation, request) || m.state.Phase != CompletedPhase || m.state.Active || m.state.StepID == 0 || m.wasStalled || m.ambiguousWrite {
		return ErrProtocol
	}
	m.state.PublicationPermitted, m.state.PublicationConfirmed = true, true
	if !m.state.DurabilityConfirmed {
		m.state.Outcome = "PublishedDurabilityUncertain"
	}
	return nil
}

// clock принимает только неубывающее ненулевое время, не исправляя часы эвристически.
func (m *IOMonitor) clock(now time.Time) error {
	if now.IsZero() || now.Before(m.lastNow) {
		return ErrProtocol
	}
	m.lastNow = now
	return nil
}

// regexpExpired сообщает, что активный вызов регулярного выражения исчерпал
// заданный пользователем срок; файловые шаги по сроку не завершаются.
func (m *IOMonitor) regexpExpired(now time.Time) bool {
	return m.state.Active && m.state.Kind == "Regexp" && !now.Before(m.state.Deadline)
}

// begin фиксирует выданный permit нового step, проверяя bindings,
// единственный active вызов, kind и publication право до назначения срока шага.
// Просроченный промежуток между шагами операцию не отменяет: это признак долгой
// операции, а не отказа (см. IOPolicy).
func (m *IOMonitor) begin(operation, request, step uint64, kind string, publishing, compute bool, now time.Time, regexpBudget time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matches(operation, request) {
		return ErrStaleReply
	}
	if err := m.clock(now); err != nil {
		return err
	}
	if m.state.Phase != RunningPhase {
		return ErrLateReply
	}
	if m.state.Active || step <= m.state.StepID || step == 0 {
		return ErrProtocol
	}
	if m.state.Backpressured {
		return ErrProtocol
	}
	if !compute && !validIOKind(kind) || compute && kind != "Regexp" || publishing && kind != "Rename" && kind != "Link" && kind != "ReplaceFile" && kind != "Open" && kind != "WriteAt" {
		return ErrProtocol
	}
	m.state.Active = true
	m.state.StepID = step
	m.state.Kind = kind
	budget := m.policy.FileBudget
	if compute {
		budget = m.policy.RegexpBudget
		if regexpBudget < 0 {
			return ErrProtocol
		}
		if regexpBudget > 0 {
			budget = regexpBudget
		}
	}
	m.state.Deadline = now.Add(budget)
	m.state.Overdue = false
	if publishing {
		m.state.PublicationPermitted = true
	}
	return nil
}

// Begin записывает именно выданное разрешение, а не неподтверждённый запрос worker.
// Begin принимает текущие operation/request, новый возрастающий step,
// разрешённый файловый kind, флаг publishing и монотонное now. Publishing
// допустим лишь Rename/Link/ReplaceFile. Возвращает stale/late/protocol/timeout
// либо nil после выдачи единственного Active permit со своим FileBudget.
// Это фиксация parent permit, не доверие к неподтверждённому child запросу.
func (m *IOMonitor) Begin(operation, request, step uint64, kind string, publishing bool, now time.Time) error {
	return m.begin(operation, request, step, kind, publishing, false, now, 0)
}

// BeginRegexp принимает operation/request/возрастающий step и монотонное now.
// Возвращает исход BeginRegexpBudget с policy RegexpBudget: ошибку binding/
// состояния/срока либо nil для одного непрерываемого вычислительного вызова.
func (m *IOMonitor) BeginRegexp(operation, request, step uint64, now time.Time) error {
	return m.BeginRegexpBudget(operation, request, step, now, 0)
}

// BeginRegexpBudget выдаёт разрешение одному непрерываемому вычислению.
// operation/request/step должны совпадать с текущим владельцем, now монотонен,
// budget задаёт срок вызова (ноль — policy). Возвращает ошибку версии/состояния/
// бюджета, не продлевая общий поиск; значение выбирает parent, а не дочерний кадр.
func (m *IOMonitor) BeginRegexpBudget(operation, request, step uint64, now time.Time, budget time.Duration) error {
	if budget < 0 {
		return ErrProtocol
	}
	return m.begin(operation, request, step, "Regexp", false, true, now, budget)
}

// End принимает bindings operation/request/step, факты success/published/durable
// и монотонное now. Возвращает stale/protocol/late/timeout либо nil после
// освобождения Active и нового срока следующего шага. Подтверждённый published
// учитывается даже при позднем ответе после Cancel; durable допустим только
// после успешной публикации. Ошибка не разрешает объявлять внешний эффект отменённым.
func (m *IOMonitor) End(operation, request, step uint64, success, published, durable bool, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matches(operation, request) {
		return ErrStaleReply
	}
	if err := m.clock(now); err != nil {
		return err
	}
	if step != m.state.StepID || !m.state.Active {
		return ErrProtocol
	}
	if published && !m.state.PublicationPermitted || durable && !published && !m.state.PublicationConfirmed || durable && !success {
		return ErrProtocol
	}
	if published {
		m.state.PublicationConfirmed = true
	}
	if success && durable {
		m.state.DurabilityConfirmed = true
	}
	if m.state.Phase != RunningPhase {
		if m.state.PublicationConfirmed {
			m.state.Outcome = "PublishedDurabilityUncertain"
			if m.state.DurabilityConfirmed {
				m.state.Outcome = "Published"
			}
		}
		return ErrLateReply
	}
	if m.regexpExpired(now) {
		m.cancel(m.state.Deadline, "TimeLimit")
		return ErrIOTimedOut
	}
	m.state.Active = false
	m.state.Kind = ""
	m.state.Deadline = now.Add(m.policy.FileBudget)
	m.state.Overdue = false
	return nil
}

// cancel запрещает новые permits, блокирует ресурс при выполняемом вызове или
// разрешённой публикации и сохраняет неопределённость Write/Sync/Close или
// публикации; известный эффект не стирается Cancel.
func (m *IOMonitor) cancel(now time.Time, outcome string) {
	m.state.Backpressured = false
	m.state.CancelledAt = now
	m.state.Phase = CancellingPhase
	m.state.Outcome = outcome
	// Ресурс блокируется, только пока разрешённый вызов может выполняться или
	// выдано разрешение публикации. Без разрешения worker файловых вызовов не делает
	// (contracts/bridge-worker.md, BeginIO/PermitIO), а блокировка простаивающего
	// владельца при его остановке отменяла бы параллельные readonly чтения других
	// workers (страницы результатов во время перезапуска Bulk после Cancel поиска).
	// Неподтверждённый выход блокирует ресурс через StalledPhase в Tick.
	m.state.ResourceBlocked = m.state.Active || m.state.PublicationPermitted
	m.ambiguousWrite = m.state.Active && (m.state.Kind == "WriteAt" || m.state.Kind == "Sync" || m.state.Kind == "Close")
	if m.state.PublicationPermitted && !m.state.PublicationConfirmed {
		m.state.Outcome = "RecoveryRequired"
	} else if m.state.PublicationConfirmed {
		m.state.Outcome = "PublishedDurabilityUncertain"
		if m.state.DurabilityConfirmed {
			m.state.Outcome = "Published"
		}
	}
}

// Cancel принимает монотонное now и запрашивает исход Cancelled через
// CancelWithOutcome. Возвращает ошибку часов/фазы либо nil запроса отмены;
// успех не подтверждает физический Exit и не разблокирует resource.
func (m *IOMonitor) Cancel(now time.Time) error {
	return m.CancelWithOutcome(now, "Cancelled")
}

// CancelWithOutcome принимает монотонное now и outcome Cancelled/Failed.
// Возвращает ErrProtocol для иных исходов/часов, ErrLateReply вне Running
// либо nil после начала grace. Неопределённая публикация сохраняет
// RecoveryRequired/PublishedDurabilityUncertain вместо ложного Cancelled.
func (m *IOMonitor) CancelWithOutcome(now time.Time, outcome string) error {
	if outcome != "Cancelled" && outcome != "Failed" {
		return ErrProtocol
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.clock(now); err != nil {
		return err
	}
	if m.state.Phase != RunningPhase {
		return ErrLateReply
	}
	m.cancel(now, outcome)
	return nil
}

// Tick принимает монотонное now и возвращает новые ControlAction для owner:
// Cancel по сроку вызова регулярного выражения, Kill после CancelGrace и IOStalled
// после CancelBudget. Просроченный файловый шаг или запуск только получает
// Overdue: отмену запрашивает пользователь (см. IOPolicy). Переходы однократны;
// неверные часы дают пустой список. Метод сам не посылает сигналов и не
// выполняет Wait. Backpressure не имеет общего рабочего deadline, но запрос
// Cancel продолжает ограничиваться теми же grace/budget.
func (m *IOMonitor) Tick(now time.Time) []ControlAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clock(now) != nil {
		return nil
	}
	var actions []ControlAction
	if m.state.Phase == RunningPhase && !m.state.Backpressured && !now.Before(m.state.Deadline) {
		if m.regexpExpired(now) {
			m.cancel(m.state.Deadline, "TimeLimit")
			actions = append(actions, CancelAction)
		} else {
			m.state.Overdue = true
		}
	}
	if m.state.Phase == CancellingPhase && !now.Before(m.state.CancelledAt.Add(m.policy.CancelGrace)) {
		m.state.Phase = KillingPhase
		m.state.KillRequested = true
		actions = append(actions, KillAction)
	}
	if m.state.Phase == KillingPhase && !now.Before(m.state.CancelledAt.Add(m.policy.CancelBudget)) {
		m.state.Phase = StalledPhase
		m.wasStalled = true
		m.state.ResourceBlocked = true
		if m.state.Outcome != "RecoveryRequired" && m.state.Outcome != "PublishedDurabilityUncertain" {
			m.state.Outcome = "IOStalled"
		}
		actions = append(actions, StalledAction)
	}
	return actions
}

// Backpressure — ожидание кредита потребителя, а не исполняемый файловый вызов.
// Его срок не ограничивает объём операции; Cancel продолжает иметь бюджет ≤1 с.
// PauseOutput принимает монотонное now и приостанавливает рабочий deadline
// при ожидании кредита потребителя между вызовами. Возвращает ErrProtocol
// либо nil; Active вызов или повторная пауза запрещены. Физическая отмена
// остаётся ограниченной, отсутствие новых данных не означает медленный I/O,
// поэтому признак Overdue на время паузы снимается.
func (m *IOMonitor) PauseOutput(now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.clock(now); err != nil {
		return err
	}
	if m.state.Phase != RunningPhase || m.state.Active || m.state.Backpressured {
		return ErrProtocol
	}
	m.state.Backpressured = true
	m.state.Overdue = false
	return nil
}

// ResumeOutput принимает монотонное now после backpressure. Возвращает
// ErrLateReply вне Running, ErrProtocol без паузы/при неверных часах либо nil
// после восстановления срока следующего вызова now+FileBudget.
func (m *IOMonitor) ResumeOutput(now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.clock(now); err != nil {
		return err
	}
	if m.state.Phase != RunningPhase {
		return ErrLateReply
	}
	if !m.state.Backpressured {
		return ErrProtocol
	}
	m.state.Backpressured = false
	m.state.Deadline = now.Add(m.policy.FileBudget)
	m.state.Overdue = false
	return nil
}

// Complete принимает текущие operation/request и монотонное now. Возвращает
// исход Finish(...,Completed,...); активный или просроченный шаг не считается
// завершённым. Факт публикации и её неопределённость сохраняются отдельно.
func (m *IOMonitor) Complete(operation, request uint64, now time.Time) error {
	return m.Finish(operation, request, "Completed", now)
}

// Finish принимает текущие operation/request, outcome Completed/Incomplete/
// Failed и монотонное now. Возвращает protocol/stale/late либо nil
// после CompletedPhase без Active вызова. Разрешённая, но неподтверждённая
// публикация даёт RecoveryRequired и сохраняет блокировку; нет общего cutoff
// по суммарной длительности множества быстрых шагов, а поздний ответ после
// FileBudget принимается (см. IOPolicy).
func (m *IOMonitor) Finish(operation, request uint64, outcome string, now time.Time) error {
	if outcome != "Completed" && outcome != "Incomplete" && outcome != "Failed" {
		return ErrProtocol
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matches(operation, request) {
		return ErrStaleReply
	}
	if err := m.clock(now); err != nil {
		return err
	}
	if m.state.Phase != RunningPhase {
		return ErrLateReply
	}
	if m.state.Active {
		return ErrProtocol
	}
	m.state.Phase = CompletedPhase
	m.state.Overdue = false
	m.state.Outcome = outcome
	if m.state.PublicationPermitted && !m.state.PublicationConfirmed {
		m.state.Outcome = "RecoveryRequired"
		m.state.ResourceBlocked = true
	} else if m.state.PublicationConfirmed && !m.state.DurabilityConfirmed {
		m.state.Outcome = "PublishedDurabilityUncertain"
	}
	return nil
}

// Exited принимает монотонное now после физического Wait процесса и отмечает
// ExitedPhase. Результата нет; неверное время игнорируется. Прежний Running,
// спорная запись/публикация или IOStalled сохраняют ResourceBlocked до Inspected.
// Сам метод Wait не выполняет и не делает неизвестный исход безопасным.
func (m *IOMonitor) Exited(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clock(now) != nil {
		return
	}
	previous := m.state.Phase
	m.state.Phase = ExitedPhase
	m.state.Active = false
	if previous == RunningPhase {
		m.state.Outcome = "WorkerFailed"
		m.state.ResourceBlocked = true
	} else {
		m.state.ResourceBlocked = m.wasStalled || m.ambiguousWrite || m.state.PublicationPermitted
	}
}

// Inspected снимает ResourceBlocked только после ExitedPhase. Параметров нет;
// возвращает ErrProtocol до подтверждённого выхода либо nil. Фактическое
// обследование участников и источника caller выполняет до этого подтверждения.
func (m *IOMonitor) Inspected() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Phase != ExitedPhase {
		return ErrProtocol
	}
	m.state.ResourceBlocked = false
	return nil
}

// Snapshot возвращает согласованную копию IOSnapshot под mutex, без I/O.
// Флаги permit/effect/durability независимы от строки Outcome; KillRequested
// не доказывает физический выход owner.
func (m *IOMonitor) Snapshot() IOSnapshot { m.mu.Lock(); defer m.mu.Unlock(); return m.state }

// continueOwnedSave отличает успешный промежуточный RPC живого Save owner от
// завершения всей публикации. Вызывается Supervisor только для зарегистрированной
// capability с тем же operation ID. При выходе владельца Exited снова требует
// обследование; отменённый/зависший/ошибочный шаг этот метод не разблокирует.
func (m *IOMonitor) continueOwnedSave(operation, request uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matches(operation, request) || m.state.Phase != CompletedPhase || m.state.Active || m.wasStalled || m.ambiguousWrite {
		return ErrProtocol
	}
	m.state.ResourceBlocked = false
	return nil
}
