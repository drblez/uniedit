package worker

import (
	"context"
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"io"
	"sync"
	"time"
)

// ErrIOStalled — выход владельца I/O не подтверждён.
var ErrIOStalled = errors.New("выход владельца I/O не подтверждён")

// RemoteError содержит allowlist Code и числовые OperationID/RequestID.
// Error проверяет Code перед выводом; native/user строки сюда не копируются.
type RemoteError struct {
	Code                   string
	OperationID, RequestID uint64
}

// ProcessError скрывает исходную cause запуска/pipe, сохраняя errors.Is через Unwrap.
type ProcessError struct{ cause error }

// Error возвращает фиксированное безопасное сообщение запуска/транспорта.
// Исходная причина и её потенциальные пути в строку не включаются.
func (e *ProcessError) Error() string {
	return "ошибка транспорта или запуска worker"
}

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (e *ProcessError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Error возвращает allowlist Code и числовые operation/request IDs;
// неизвестный/пустой Code заменяется InternalFailure, nil receiver — фиксированной
// ошибкой. Исходный текст child/путь/поисковый запрос не сериализуется.
func (e *RemoteError) Error() string {
	if e == nil {
		return "ошибка worker"
	}
	code := e.Code
	if code == "" || !validWorkerCode(code) {
		code = "InternalFailure"
	}
	return fmt.Sprintf("worker %s (operation=%d request=%d)", code, e.OperationID, e.RequestID)
}

// CallResult содержит owned terminal Frame, Err и отдельное IO evidence.
// Nil Err подтверждает RPC, не закрытие physical owner; публикация может быть
// подтверждена даже вместе с ошибкой и учитывается по IO/Frame совместно.
type CallResult struct {
	Frame Frame
	Err   error
	IO    IOSnapshot
}

// Future владеет bounded events/result каналами одного запроса; complete
// публикует terminal ровно один раз и закрывает каналы. Caller drain-ит
// events и получает один result, не создавая неограниченный массив результата.
type Future struct {
	complete sync.Once
	events   chan Frame
	result   chan CallResult
}

// Events возвращает заимствованный receive-only bounded канал Frame событий.
// Caller потребляет его для backpressure до закрытия; payload каждой порции
// принадлежит получателю. Закрытие не заменяет проверку Result/physical Wait.
func (f *Future) Events() <-chan Frame { return f.events }

// Result возвращает receive-only канал ровно одного CallResult с последующим
// закрытием. Caller проверяет Frame/Err/IO совместно; повторное чтение закрытого
// канала не является новым успешным результатом. События нужно drain-ить отдельно.
func (f *Future) Result() <-chan CallResult { return f.result }

// pendingCall сохраняет ctx, owned frame/payload, future и копию resources
// принятого запроса до исполнения либо подтверждённого отказа очереди.
type pendingCall struct {
	ctx       context.Context
	frame     Frame
	future    *Future
	resources []ResourceKey
}

// processEvent передаёт reader/writer успешного Start, terminal err Wait
// либо unconfirmed panic. started и unconfirmed не являются доказательством Exit.
type processEvent struct {
	reader      io.ReadCloser
	writer      io.WriteCloser
	err         error
	started     bool
	unconfirmed bool
}

// SupervisorSnapshot содержит Role/PID, Ready handshake, Alive ownership и
// Stalled неподтверждённого выхода. Queue — pending count, IO — evidence,
// WaitConfirmed — физическое завершение, Resources — отдельная копия удержанных
// keys. Ни сигнал Kill, ни отсутствие ответа не подменяют WaitConfirmed.
type SupervisorSnapshot struct {
	Role                  Role
	PID                   int
	Ready, Alive, Stalled bool
	Queue                 int
	IO                    IOSnapshot
	WaitConfirmed         bool
	Resources             []ResourceKey
}

// Supervisor — один слот процесса. До фактического Wait он не закрывает done и
// не создаёт замену. Start/Wait, pipe reader/writer и watchdog имеют явных владельцев.
type Supervisor struct {
	mu       sync.Mutex
	role     Role
	factory  ProcessFactory
	policy   IOPolicy
	process  ChildProcess
	requests chan pendingCall
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	snapshot SupervisorSnapshot
	admit    func([]ResourceKey) error
}

// NewSupervisor принимает role, заимствованную factory нового ChildProcess
// и checked policy. Возвращает owned Supervisor либо ErrInvalidBudget/ErrBusy.
// Успех запускает actor и startup/Hello асинхронно; caller обязан Stop/Wait.
// Глобальный role slot удерживается до фактического выхода и завершения pipe owners.
func NewSupervisor(role Role, factory ProcessFactory, policy IOPolicy) (*Supervisor, error) {
	return newSupervisor(role, factory, policy, nil)
}

// newSupervisor резервирует global role slot, создаёт bounded request queue
// и actor с необязательной повторной проверкой resources через admit.
func newSupervisor(role Role, factory ProcessFactory, policy IOPolicy, admit func([]ResourceKey) error) (*Supervisor, error) {
	if !validRole(role) || factory == nil || policy.Validate() != nil {
		return nil, ErrInvalidBudget
	}
	if err := acquireRoleSlot(role); err != nil {
		return nil, err
	}
	s := &Supervisor{role: role, factory: factory, policy: policy, admit: admit, requests: make(chan pendingCall, QueueCapacity), stop: make(chan struct{}), done: make(chan struct{}), snapshot: SupervisorSnapshot{Role: role, Alive: true}}
	go s.run()
	return s, nil
}

// Submit принимает ctx и валидный Start/ReadViewport frame точной роли,
// с ненулевыми operation/request IDs и payload≤256 КиБ. Возвращает owned Future
// либо protocol/cancel/queue/stalled ошибку. Payload копируется до enqueue;
// принятый запрос требует drain и терминального исхода, срок общего поиска не вводится.
func (s *Supervisor) Submit(ctx context.Context, frame Frame) (*Future, error) {
	return s.submit(ctx, frame, []ResourceKey{{Generation: 1}})
}

// submit валидирует запрос, копирует payload/resources и неблокирующе
// принимает его в bounded queue, сохраняя единственный физический owner.
func (s *Supervisor) submit(ctx context.Context, frame Frame, resources []ResourceKey) (*Future, error) {
	if ctx == nil || frame.Header.Validate() != nil || frame.Header.Role != s.role || (frame.Header.Kind != StartMessage && frame.Header.Kind != ReadViewportMessage) || len(frame.Payload) > MaxPayloadBytes {
		return nil, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.snapshot.Alive || s.snapshot.Stalled {
		return nil, ErrIOStalled
	}
	select {
	case <-s.stop:
		return nil, ErrQueueClosed
	default:
	}
	future := &Future{events: make(chan Frame, QueueCapacity-2), result: make(chan CallResult, 1)}
	frame.Payload = append([]byte(nil), frame.Payload...)
	select {
	case s.requests <- pendingCall{ctx: ctx, frame: frame, future: future, resources: append([]ResourceKey(nil), resources...)}:
		return future, nil
	default:
		return nil, ErrBusy
	}
}

// Snapshot возвращает копию состояния и отдельный slice Resources под mutex.
// Queue измеряется в принятых запросах, PID/Ready/Alive/WaitConfirmed независимы;
// получение снимка не ждёт файл/процесс и не освобождает ресурс.
func (s *Supervisor) Snapshot() SupervisorSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.snapshot
	snapshot.Resources = append([]ResourceKey(nil), snapshot.Resources...)
	snapshot.Queue = len(s.requests)
	return snapshot
}

// Stop однократно закрывает управляющий stop канал и запрещает новые запросы.
// Не возвращает результата и не выполняет Wait синхронно; actor сам соблюдает
// Cancel/Kill grace и держит done открытым, пока физический выход не подтверждён.
func (s *Supervisor) Stop() { s.stopOnce.Do(func() { close(s.stop) }) }

// Wait принимает обязательный ctx ожидания и возвращает nil после закрытия
// done, ошибку контекста либо ErrIOStalled при неподтверждённом зависшем owner.
// Wait не запрашивает Stop сам и не утверждает успех пользовательского задания.
// До фактического завершения нельзя освобождать physical slot/закреплённые файлы.
func (s *Supervisor) Wait(ctx context.Context) error {
	if ctx == nil {
		return ErrProtocol
	}
	select {
	case <-s.done:
		return nil
	default:
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		if s.Snapshot().Stalled {
			return ErrIOStalled
		}
		return ctx.Err()
	}
}

// setState выполняет короткое обновление snapshot под mu без файловых вызовов.
func (s *Supervisor) setState(change func(*SupervisorSnapshot)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.snapshot)
}

// finishCall однократно публикует терминальный result и закрывает оба канала Future.
func finishCall(call *pendingCall, result CallResult) {
	if call == nil {
		return
	}
	call.future.complete.Do(func() { call.future.result <- result; close(call.future.result); close(call.future.events) })
}

// run владеет actor состоянием, отдельными Start/Wait и pipe goroutines.
// Watchdog остаётся работоспособным при output backpressure и блокирующем I/O.
// Cancel/Kill не закрывают done до physical Wait и завершения pipe owners;
// panic также сохраняет global slot и спорные resource/publication evidence.
func (s *Supervisor) run() {
	var process ChildProcess
	var processEvents chan processEvent
	var reader io.ReadCloser
	var writer io.WriteCloser
	var readerDone, writerDone chan struct{}
	var active *pendingCall
	var monitor *IOMonitor
	var stopPipes context.CancelFunc
	defer func() {
		if value := recover(); value != nil {
			cause, _ := value.(error)
			fault := &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}
			ioState := IOSnapshot{Phase: StalledPhase, ResourceBlocked: true, Outcome: "InternalFailure"}
			if monitor != nil {
				ioState = monitor.Snapshot()
				ioState.Phase = StalledPhase
				ioState.ResourceBlocked = true
				if ioState.PublicationPermitted {
					ioState.Outcome = "RecoveryRequired"
				}
			}
			s.setState(func(v *SupervisorSnapshot) { v.Stalled = true; v.Ready = false; v.IO = ioState })
			finishCall(active, CallResult{Err: fault, IO: ioState})
			active = nil
			s.rejectPending(fault)
			s.Stop()
			if stopPipes != nil {
				stopPipes()
			}
			if process != nil && !s.Snapshot().WaitConfirmed {
				_ = safeKill(process)
				for {
					event := <-processEvents
					if event.started {
						reader, writer = event.reader, event.writer
						_ = safeKill(process)
						continue
					}
					if event.unconfirmed {
						continue
					}
					s.setState(func(v *SupervisorSnapshot) { v.Alive = false; v.WaitConfirmed = true })
					break
				}
			}
			if reader != nil {
				if err := reader.Close(); err != nil {
					s.setState(func(v *SupervisorSnapshot) { v.Ready = false })
				}
			}
			if writer != nil {
				if err := writer.Close(); err != nil {
					s.setState(func(v *SupervisorSnapshot) { v.Ready = false })
				}
			}
			if readerDone != nil {
				<-readerDone
			}
			if writerDone != nil {
				<-writerDone
			}
		}
		releaseRoleSlot(s.role)
		close(s.done)
	}()
	// Политика не позволяет бесконечно повторять запуск или файловый запрос.
	var err error
	process, err = safeFactory(s.factory)
	if err != nil {
		s.setState(func(v *SupervisorSnapshot) { v.Alive = false; v.WaitConfirmed = true })
		s.rejectPending(&ProcessError{cause: err})
		return
	}
	s.mu.Lock()
	s.process = process
	s.mu.Unlock()
	processEvents = make(chan processEvent, 2)
	go func() {
		defer func() {
			if value := recover(); value != nil {
				cause, _ := value.(error)
				processEvents <- processEvent{err: &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}, unconfirmed: true}
			}
		}()
		reader, writer, startError := process.Start()
		if startError != nil {
			processEvents <- processEvent{err: startError}
			return
		}
		processEvents <- processEvent{reader: reader, writer: writer, started: true}
		processEvents <- processEvent{err: process.Wait()}
	}()
	frames := make(chan frameRead)
	writeErrors := make(chan error, 1)
	outbound := make(chan Frame, QueueCapacity)
	pipeCtx, pipeCancel := context.WithCancel(context.Background())
	stopPipes = pipeCancel
	defer stopPipes()
	var pendingOutput *Frame
	var tracker *ReplyTracker
	var startupMonitor *IOMonitor
	startupMonitor, _ = NewIOMonitor(s.policy)
	_ = startupMonitor.Start(1, 1, time.Now())
	ready := false
	stopping := false
	waitConfirmed := false
	var stopSignal <-chan struct{} = s.stop
	ticker := time.NewTicker(s.policy.PollInterval)
	defer ticker.Stop()
	var lastRequest uint64
	var abortCause error
	// State handler допускает ровно один Save. Между его RPC удерживается
	// только проверенное permit/EndIO evidence одной capability, без RAM журнала.
	var saveHandle, saveOperation uint64
	var saveEvidence IOSnapshot
	// Экспорт имеет отдельный operation/capability scope в Bulk процессе.
	var exportHandle, exportOperation uint64
	var exportEvidence IOSnapshot
	fileResources := make(map[uint64][]ResourceKey)
	updateResources := func() {
		set := make(map[ResourceKey]bool)
		for _, keys := range fileResources {
			for _, key := range keys {
				set[key] = true
			}
		}
		if active != nil {
			for _, key := range active.resources {
				set[key] = true
			}
		}
		keys := make([]ResourceKey, 0, len(set))
		for key := range set {
			keys = append(keys, key)
		}
		s.setState(func(v *SupervisorSnapshot) { v.Resources = keys })
	}
	finishActive := func(result CallResult) {
		if active != nil {
			pendingOutput = nil
			finishCall(active, result)
			active = nil
			tracker = nil
		}
	}
	send := func(frame Frame) error {
		select {
		case outbound <- frame:
			return nil
		default:
			return ErrBusy
		}
	}
	requestCancel := func(now time.Time) {
		pendingOutput = nil
		if !ready {
			monitor = startupMonitor
		}
		if monitor == nil {
			monitor, _ = NewIOMonitor(s.policy)
			_ = monitor.Start(1, 1, now)
		}
		if monitor.Snapshot().Phase == RunningPhase {
			outcome := "Cancelled"
			if abortCause != nil && !errors.Is(abortCause, context.Canceled) && !errors.Is(abortCause, context.DeadlineExceeded) {
				outcome = "Failed"
			}
			_ = monitor.CancelWithOutcome(now, outcome)
		}
		if active != nil {
			tracker.Cancel()
			header := active.frame.Header
			header.Kind = CancelMessage
			if err := send(Frame{Header: header}); err != nil {
				processKillError := process.Kill()
				if processKillError != nil && !errors.Is(processKillError, ErrBusy) {
					s.setState(func(v *SupervisorSnapshot) { v.IO = monitor.Snapshot() })
				}
			}
		}
	}
	for {
		var requests <-chan pendingCall
		var frameInput <-chan frameRead = frames
		var deliver chan Frame
		var delivery Frame
		if pendingOutput != nil {
			frameInput = nil
			if active != nil && !stopping {
				deliver = active.future.events
				delivery = *pendingOutput
			}
		}
		if ready && !stopping && active == nil {
			requests = s.requests
		}
		select {
		case deliver <- delivery:
			pendingOutput = nil
			if err := monitor.ResumeOutput(time.Now()); err != nil {
				stopping = true
				requestCancel(time.Now())
			}
		case call := <-requests:
			active = &call
			if s.admit != nil {
				if err := s.admit(call.resources); err != nil {
					finishCall(&call, CallResult{Err: err})
					active = nil
					continue
				}
			}
			if err := call.ctx.Err(); err != nil {
				finishCall(&call, CallResult{Err: err})
				active = nil
				continue
			}
			if call.frame.Header.RequestID <= lastRequest {
				finishCall(&call, CallResult{Err: ErrStaleReply})
				active = nil
				continue
			}
			lastRequest = call.frame.Header.RequestID
			active = &call
			updateResources()
			monitor, _ = NewIOMonitor(s.policy)
			_ = monitor.Start(call.frame.Header.OperationID, call.frame.Header.RequestID, time.Now())
			if s.role == StateRole && IsSaveCommand(call.frame.Header.Command) && call.frame.Header.Command != SaveOpenCommand && call.frame.Header.Handle == saveHandle && call.frame.Header.OperationID == saveOperation && saveHandle != 0 {
				if err := monitor.carryOwnedPublication(saveEvidence); err != nil {
					finishActive(CallResult{Err: err})
					continue
				}
			}
			if s.role == BulkRole && IsExportCommand(call.frame.Header.Command) && call.frame.Header.Command != ExportOpenCommand && call.frame.Header.Handle == exportHandle && call.frame.Header.OperationID == exportOperation && exportHandle != 0 {
				if err := monitor.carryOwnedPublication(exportEvidence); err != nil {
					finishActive(CallResult{Err: err})
					continue
				}
			}
			tracker, _ = NewReplyTracker(call.frame.Header)
			if err := send(call.frame); err != nil {
				requestCancel(time.Now())
				stopping = true
			}
		case <-stopSignal:
			stopSignal = nil
			stopping = true
			s.rejectPending(ErrQueueClosed)
			if monitor == nil || monitor.Snapshot().Phase == CompletedPhase {
				monitor, _ = NewIOMonitor(s.policy)
				_ = monitor.Start(1, 1, time.Now())
			}
			requestCancel(time.Now())
			if active == nil && writer != nil {
				if err := writer.Close(); err != nil {
					processKillError := process.Kill()
					if processKillError != nil && !errors.Is(processKillError, ErrBusy) {
						s.setState(func(v *SupervisorSnapshot) { v.IO = monitor.Snapshot() })
					}
				}
			}
		case event := <-processEvents:
			if event.unconfirmed {
				stopping = true
				requestCancel(time.Now())
				s.setState(func(v *SupervisorSnapshot) { v.Stalled = true; v.Ready = false })
				finishActive(CallResult{Err: ErrIOStalled})
				s.rejectPending(ErrIOStalled)
				continue
			}
			if event.started {
				reader, writer = event.reader, event.writer
				s.setState(func(v *SupervisorSnapshot) { v.PID = process.PID() })
				readerDone = make(chan struct{})
				writerDone = make(chan struct{})
				go func() {
					defer func() {
						if value := recover(); value != nil {
							cause, _ := value.(error)
							select {
							case frames <- frameRead{err: &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}}:
							case <-pipeCtx.Done():
							}
						}
						close(readerDone)
					}()
					for {
						frame, err := ReadFrame(reader)
						select {
						case frames <- frameRead{frame, err}:
						case <-pipeCtx.Done():
							return
						}
						if err != nil {
							return
						}
					}
				}()
				go func() {
					defer func() {
						if value := recover(); value != nil {
							cause, _ := value.(error)
							select {
							case writeErrors <- &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}:
							case <-pipeCtx.Done():
							}
						}
						close(writerDone)
					}()
					for {
						select {
						case <-pipeCtx.Done():
							return
						case frame := <-outbound:
							if err := WriteFrame(writer, frame); err != nil {
								select {
								case writeErrors <- err:
								case <-pipeCtx.Done():
								}
								return
							}
						}
					}
				}()
				if stopping || startupMonitor.Snapshot().KillRequested {
					if err := process.Kill(); err != nil {
						s.setState(func(v *SupervisorSnapshot) { v.IO = startupMonitor.Snapshot() })
					}
				}
			} else {
				waitConfirmed = true
				now := time.Now()
				if monitor != nil {
					monitor.Exited(now)
				}
				startupMonitor.Exited(now)
				s.setState(func(v *SupervisorSnapshot) {
					v.Alive = false
					v.Ready = false
					v.WaitConfirmed = true
					if monitor != nil {
						v.IO = monitor.Snapshot()
					}
				})
				if active != nil {
					failure := event.err
					if abortCause != nil {
						failure = abortCause
					}
					switch monitor.Snapshot().Outcome {
					case "Cancelled":
						failure = context.Canceled
					case "IOTimeLimit", "TimeLimit":
						failure = ErrIOTimedOut
					case "RecoveryRequired", "PublishedDurabilityUncertain", "Published":
						failure = &RemoteError{Code: "RecoveryRequired", OperationID: active.frame.Header.OperationID, RequestID: active.frame.Header.RequestID}
					}
					if failure == nil {
						failure = io.ErrUnexpectedEOF
					}
					finishActive(CallResult{Err: failure, IO: monitor.Snapshot()})
				}
				s.rejectPending(ErrQueueClosed)
				stopPipes()
				if reader != nil {
					if err := reader.Close(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
						s.setState(func(v *SupervisorSnapshot) { v.Ready = false })
					}
				}
				if writer != nil {
					if err := writer.Close(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
						s.setState(func(v *SupervisorSnapshot) { v.Ready = false })
					}
				}
				if readerDone != nil {
					<-readerDone
				}
				if writerDone != nil {
					<-writerDone
				}
				return
			}
		case err := <-writeErrors:
			if err != nil {
				if abortCause == nil {
					abortCause = &ProcessError{cause: err}
				}
				stopping = true
				requestCancel(time.Now())
			}
		case event := <-frameInput:
			if event.err != nil {
				if !waitConfirmed {
					stopping = true
					requestCancel(time.Now())
				}
				continue
			}
			frame := event.frame
			if !ready {
				if frame.Header.Kind != HelloMessage || frame.Header.Role != s.role || stopping {
					stopping = true
					requestCancel(time.Now())
					continue
				}
				if err := startupMonitor.Complete(1, 1, time.Now()); err != nil {
					stopping = true
					requestCancel(time.Now())
					continue
				}
				ready = true
				s.setState(func(v *SupervisorSnapshot) { v.Ready = true })
				continue
			}
			if active == nil {
				continue
			}
			if stopping {
				if (frame.Header.Kind == EndIOMessage || frame.Header.Kind == EndComputeMessage) && tracker.Accept(frame.Header) == nil {
					_ = monitor.End(frame.Header.OperationID, frame.Header.RequestID, frame.Header.StepID, frame.Header.Code == "", frame.Header.Published, frame.Header.Durable, time.Now())
				}
				continue
			}
			if err := tracker.Accept(frame.Header); err != nil {
				if errors.Is(err, ErrStaleReply) || errors.Is(err, ErrLateReply) {
					continue
				}
				stopping = true
				requestCancel(time.Now())
				continue
			}
			now := time.Now()
			switch frame.Header.Kind {
			case BeginIOMessage, BeginComputeMessage:
				if s.admit != nil {
					if err := s.admit(active.resources); err != nil {
						stopping = true
						requestCancel(now)
						continue
					}
				}
				if frame.Header.Kind == BeginIOMessage && frame.Header.Handle != 0 {
					fileResources[frame.Header.Handle] = append([]ResourceKey(nil), active.resources...)
					if len(fileResources) > 16 {
						stopping = true
						requestCancel(now)
						continue
					}
					updateResources()
				}
				var err error
				if frame.Header.Kind == BeginIOMessage {
					err = monitor.Begin(frame.Header.OperationID, frame.Header.RequestID, frame.Header.StepID, frame.Header.IOKind, frame.Header.Publishing, now)
				} else {
					err = monitor.BeginRegexpBudget(frame.Header.OperationID, frame.Header.RequestID, frame.Header.StepID, now, time.Duration(active.frame.Header.RegexpBudgetNanos))
				}
				if err != nil {
					stopping = true
					requestCancel(now)
					continue
				}
				if err = tracker.Permit(frame.Header.StepID); err != nil {
					stopping = true
					requestCancel(now)
					continue
				}
				permit := frame.Header
				permit.Kind = PermitIOMessage
				if frame.Header.Kind == BeginComputeMessage {
					permit.Kind = PermitComputeMessage
				}
				if err = send(Frame{Header: permit}); err != nil {
					stopping = true
					requestCancel(now)
				}
			case EndIOMessage, EndComputeMessage:
				if frame.Header.Kind == EndIOMessage && (frame.Header.IOKind == "Close" && frame.Header.Code == "" || frame.Header.IOKind == "Open" && frame.Header.Code != "") {
					delete(fileResources, frame.Header.Handle)
					updateResources()
				}
				if err := monitor.End(frame.Header.OperationID, frame.Header.RequestID, frame.Header.StepID, frame.Header.Code == "", frame.Header.Published, frame.Header.Durable, now); err != nil {
					stopping = true
					requestCancel(now)
				} else if s.role == StateRole && IsSaveCommand(active.frame.Header.Command) && active.frame.Header.Handle == saveHandle && frame.Header.OperationID == saveOperation && saveHandle != 0 {
					saveEvidence = monitor.Snapshot()
				} else if s.role == BulkRole && IsExportCommand(active.frame.Header.Command) && active.frame.Header.Handle == exportHandle && frame.Header.OperationID == exportOperation && exportHandle != 0 {
					exportEvidence = monitor.Snapshot()
				}
				if frame.Header.Kind == EndIOMessage && frame.Header.IOKind == "Close" && frame.Header.Code != "" {
					abortCause = &RemoteError{Code: "IOFailure", OperationID: frame.Header.OperationID, RequestID: frame.Header.RequestID}
					stopping = true
					requestCancel(now)
				}
			case CompletedMessage, IncompleteMessage, FailedMessage:
				if err := monitor.Finish(frame.Header.OperationID, frame.Header.RequestID, string(frame.Header.Kind), now); err != nil {
					stopping = true
					requestCancel(now)
					continue
				}
				var resultError error
				if frame.Header.Kind != CompletedMessage {
					resultError = &RemoteError{Code: frame.Header.Code, OperationID: frame.Header.OperationID, RequestID: frame.Header.RequestID}
				}
				if s.role == StateRole && frame.Header.Kind == CompletedMessage {
					switch active.frame.Header.Command {
					case SaveOpenCommand:
						if frame.Header.Handle != 0 {
							saveHandle, saveOperation, saveEvidence = frame.Header.Handle, frame.Header.OperationID, monitor.Snapshot()
						}
					case SaveCloseCommand:
						if active.frame.Header.Handle == saveHandle && frame.Header.OperationID == saveOperation {
							saveHandle, saveOperation, saveEvidence = 0, 0, IOSnapshot{}
						}
					}
				}
				// Completed здесь завершает RPC, а не всю многошаговую Save.
				if s.role == BulkRole && frame.Header.Kind == CompletedMessage && IsExportCommand(active.frame.Header.Command) {
					switch active.frame.Header.Command {
					case ExportOpenCommand:
						if frame.Header.Handle != 0 {
							exportHandle, exportOperation, exportEvidence = frame.Header.Handle, frame.Header.OperationID, monitor.Snapshot()
						}
					case ExportPublishedCommand:
						if active.frame.Header.Handle == exportHandle && frame.Header.OperationID == exportOperation && exportHandle != 0 {
							var requested platform.ExportTargetEvidence
							reply, err := decodeExportStep(CallResult{Frame: frame}, exportHandle, exportOperation)
							if err == nil && reply.Published {
								if decodeReply(active.frame.Payload, &requested) != nil || !validExportEvidence(requested) || requested.SHA256 == [32]byte{} || reply.Evidence != requested {
									stopping = true
									abortCause = ErrProtocol
									requestCancel(now)
									continue
								}
								if err = monitor.confirmInspectedExportPublication(exportOperation, frame.Header.RequestID); err != nil {
									stopping = true
									abortCause = err
									requestCancel(now)
									continue
								}
								exportEvidence = monitor.Snapshot()
							}
						}
					case ExportCloseCommand:
						if active.frame.Header.Handle == exportHandle && frame.Header.OperationID == exportOperation {
							exportHandle, exportOperation, exportEvidence = 0, 0, IOSnapshot{}
						}
					}
				}
				// У зарегистрированного живого owner остаётся право следующего шага;
				// иначе случайный tick между Arm и Publish создавал ложный quarantine.
				if s.role == StateRole && frame.Header.Kind == CompletedMessage && IsSaveCommand(active.frame.Header.Command) && saveHandle != 0 && active.frame.Header.Handle == saveHandle && frame.Header.OperationID == saveOperation {
					if err := monitor.continueOwnedSave(frame.Header.OperationID, frame.Header.RequestID); err != nil {
						stopping = true
						abortCause = err
						requestCancel(now)
						continue
					}
				}
				if s.role == BulkRole && frame.Header.Kind == CompletedMessage && IsExportCommand(active.frame.Header.Command) && exportHandle != 0 && active.frame.Header.Handle == exportHandle && frame.Header.OperationID == exportOperation {
					if err := monitor.continueOwnedSave(frame.Header.OperationID, frame.Header.RequestID); err != nil {
						stopping = true
						abortCause = err
						requestCancel(now)
						continue
					}
				}
				s.setState(func(v *SupervisorSnapshot) { v.IO = monitor.Snapshot() })
				finishActive(CallResult{Frame: frame, Err: resultError, IO: monitor.Snapshot()})
			case ViewportMessage, CommitBatchMessage, ProgressMessage:
				select {
				case active.future.events <- frame:
				default:
					if frame.Header.Kind != ProgressMessage {
						if err := monitor.PauseOutput(now); err != nil {
							stopping = true
							requestCancel(now)
						} else {
							pendingOutput = &frame
						}
					}
				}
			}
		case <-ticker.C:
			now := time.Now()
			current := monitor
			if !ready {
				current = startupMonitor
			}
			if current == nil {
				continue
			}
			if active != nil && active.ctx.Err() != nil && !stopping {
				stopping = true
				requestCancel(now)
			}
			for _, action := range current.Tick(now) {
				switch action {
				case CancelAction:
					stopping = true
					requestCancel(now)
				case KillAction:
					if err := process.Kill(); err != nil && !errors.Is(err, ErrBusy) {
						s.setState(func(v *SupervisorSnapshot) { v.IO = current.Snapshot() })
					}
					stopPipes()
					if reader != nil {
						if err := reader.Close(); err != nil {
							s.setState(func(v *SupervisorSnapshot) { v.Ready = false })
						}
					}
					if writer != nil {
						if err := writer.Close(); err != nil {
							s.setState(func(v *SupervisorSnapshot) { v.Ready = false })
						}
					}
				case StalledAction:
					s.setState(func(v *SupervisorSnapshot) { v.Stalled = true; v.Ready = false; v.IO = current.Snapshot() })
					finishActive(CallResult{Err: ErrIOStalled, IO: current.Snapshot()})
					s.rejectPending(ErrIOStalled)
				}
			}
			s.setState(func(v *SupervisorSnapshot) { v.IO = current.Snapshot() })
		}
	}
}

// safeKill переводит panic Kill в безопасный WorkerPanic, не объявляя Exit.
func safeKill(process ChildProcess) (err error) {
	defer func() {
		if value := recover(); value != nil {
			cause, _ := value.(error)
			err = &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}
		}
	}()
	return process.Kill()
}

// safeFactory перехватывает panic фабрики и отвергает nil process без ошибки.
func safeFactory(factory ProcessFactory) (process ChildProcess, err error) {
	defer func() {
		if value := recover(); value != nil {
			cause, _ := value.(error)
			err = &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}
		}
	}()
	process, err = factory()
	if process == nil && err == nil {
		err = ErrProtocol
	}
	return process, err
}

// rejectPending завершает все уже принятые queue requests заданной причиной без запуска.
func (s *Supervisor) rejectPending(err error) {
	for {
		select {
		case call := <-s.requests:
			finishCall(&call, CallResult{Err: err})
		default:
			return
		}
	}
}
