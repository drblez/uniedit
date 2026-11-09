package worker

import (
	"errors"
	"sync"
	"time"
)

var ErrIOTimedOut = errors.New("истёк срок файлового шага")

type IOPolicy struct{ FileBudget, RegexpBudget, CancelGrace, CancelBudget, PollInterval time.Duration }

func DefaultIOPolicy() IOPolicy {
	return IOPolicy{FileBudget: 2 * time.Second, RegexpBudget: 30 * time.Second, CancelGrace: 250 * time.Millisecond, CancelBudget: time.Second, PollInterval: 50 * time.Millisecond}
}
func (p IOPolicy) Validate() error {
	if p.FileBudget <= 0 || p.RegexpBudget <= 0 || p.CancelGrace <= 0 || p.CancelGrace > 250*time.Millisecond || p.CancelBudget <= p.CancelGrace || p.CancelBudget > time.Second || p.PollInterval <= 0 || p.PollInterval > 50*time.Millisecond {
		return ErrInvalidBudget
	}
	return nil
}

type MonitorPhase string

const (
	IdlePhase       MonitorPhase = "Idle"
	RunningPhase    MonitorPhase = "Running"
	CancellingPhase MonitorPhase = "Cancelling"
	KillingPhase    MonitorPhase = "Killing"
	StalledPhase    MonitorPhase = "IOStalled"
	ExitedPhase     MonitorPhase = "Exited"
	CompletedPhase  MonitorPhase = "Completed"
)

type ControlAction string

const (
	CancelAction  ControlAction = "Cancel"
	KillAction    ControlAction = "Kill"
	StalledAction ControlAction = "IOStalled"
)

type IOSnapshot struct {
	Backpressured                                                                                           bool
	Phase                                                                                                   MonitorPhase
	OperationID, RequestID, StepID                                                                          uint64
	Kind                                                                                                    string
	Deadline, CancelledAt                                                                                   time.Time
	Active, KillRequested, ResourceBlocked, PublicationPermitted, PublicationConfirmed, DurabilityConfirmed bool
	Outcome                                                                                                 string
}
type IOMonitor struct {
	mu                         sync.Mutex
	policy                     IOPolicy
	state                      IOSnapshot
	lastNow                    time.Time
	ambiguousWrite, wasStalled bool
}

func NewIOMonitor(policy IOPolicy) (*IOMonitor, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	return &IOMonitor{policy: policy, state: IOSnapshot{Phase: IdlePhase}}, nil
}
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
func (m *IOMonitor) matches(operation, request uint64) bool {
	return operation == m.state.OperationID && request == m.state.RequestID
}

// carrySavePublication вызывается только Supervisor для той же зарегистрированной
// Save capability. Evidence получена из разрешённых EndIO прежнего RPC, а не
// из запроса caller/ответного DTO. Сроки и активный syscall не переносятся.
func (m *IOMonitor) carrySavePublication(previous IOSnapshot) error {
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
func (m *IOMonitor) clock(now time.Time) error {
	if now.IsZero() || now.Before(m.lastNow) {
		return ErrProtocol
	}
	m.lastNow = now
	return nil
}

func (m *IOMonitor) timeoutCode() string {
	if m.state.Kind == "Regexp" {
		return "TimeLimit"
	}
	return "IOTimeLimit"
}
func (m *IOMonitor) begin(operation, request, step uint64, kind string, publishing, compute bool, now time.Time) error {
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
	if !now.Before(m.state.Deadline) {
		m.cancel(m.state.Deadline, m.timeoutCode())
		return ErrIOTimedOut
	}
	if m.state.Active || step <= m.state.StepID || step == 0 {
		return ErrProtocol
	}
	if m.state.Backpressured {
		return ErrProtocol
	}
	if !compute && !validIOKind(kind) || compute && kind != "Regexp" || publishing && kind != "Rename" && kind != "Link" && kind != "ReplaceFile" {
		return ErrProtocol
	}
	m.state.Active = true
	m.state.StepID = step
	m.state.Kind = kind
	budget := m.policy.FileBudget
	if compute {
		budget = m.policy.RegexpBudget
	}
	m.state.Deadline = now.Add(budget)
	if publishing {
		m.state.PublicationPermitted = true
	}
	return nil
}

// Begin записывает именно выданное разрешение, а не неподтверждённый запрос worker.
func (m *IOMonitor) Begin(operation, request, step uint64, kind string, publishing bool, now time.Time) error {
	return m.begin(operation, request, step, kind, publishing, false, now)
}
func (m *IOMonitor) BeginRegexp(operation, request, step uint64, now time.Time) error {
	return m.begin(operation, request, step, "Regexp", false, true, now)
}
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
	if !now.Before(m.state.Deadline) {
		m.cancel(m.state.Deadline, m.timeoutCode())
		return ErrIOTimedOut
	}
	m.state.Active = false
	m.state.Kind = ""
	m.state.Deadline = now.Add(m.policy.FileBudget)
	return nil
}
func (m *IOMonitor) cancel(now time.Time, outcome string) {
	m.state.Backpressured = false
	m.state.CancelledAt = now
	m.state.Phase = CancellingPhase
	m.state.Outcome = outcome
	m.state.ResourceBlocked = true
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
func (m *IOMonitor) Cancel(now time.Time) error {
	return m.CancelWithOutcome(now, "Cancelled")
}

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
func (m *IOMonitor) Tick(now time.Time) []ControlAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clock(now) != nil {
		return nil
	}
	var actions []ControlAction
	if m.state.Phase == RunningPhase && !m.state.Backpressured && !now.Before(m.state.Deadline) {
		kind := "IOTimeLimit"
		if m.state.Kind == "Regexp" {
			kind = "TimeLimit"
		}
		m.cancel(m.state.Deadline, kind)
		actions = append(actions, CancelAction)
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
func (m *IOMonitor) PauseOutput(now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.clock(now); err != nil {
		return err
	}
	if m.state.Phase != RunningPhase || m.state.Active || m.state.Backpressured {
		return ErrProtocol
	}
	if !now.Before(m.state.Deadline) {
		m.cancel(m.state.Deadline, m.timeoutCode())
		return ErrIOTimedOut
	}
	m.state.Backpressured = true
	return nil
}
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
	return nil
}
func (m *IOMonitor) Complete(operation, request uint64, now time.Time) error {
	return m.Finish(operation, request, "Completed", now)
}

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
	if !now.Before(m.state.Deadline) {
		m.cancel(m.state.Deadline, "IOTimeLimit")
		return ErrIOTimedOut
	}
	m.state.Phase = CompletedPhase
	m.state.Outcome = outcome
	if m.state.PublicationPermitted && !m.state.PublicationConfirmed {
		m.state.Outcome = "RecoveryRequired"
		m.state.ResourceBlocked = true
	} else if m.state.PublicationConfirmed && !m.state.DurabilityConfirmed {
		m.state.Outcome = "PublishedDurabilityUncertain"
	}
	return nil
}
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
func (m *IOMonitor) Inspected() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Phase != ExitedPhase {
		return ErrProtocol
	}
	m.state.ResourceBlocked = false
	return nil
}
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
