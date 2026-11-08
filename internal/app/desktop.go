package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

type DesktopOptions struct {
	Startup                    StartupOptions
	BasePath, WorkerExecutable string
	Observe                    func(DesktopEvent)
}

// События не содержат текста или путей и пригодны для локальных метрик/приёмки.
type DesktopEvent struct {
	Kind       string
	DocumentID document.DocumentID
	ReadOnly   bool
	Mode       document.Mode
	Duration   time.Duration
	Bytes      uint64
}
type desktopJob struct {
	path                 string
	action               uint64
	document             uint64
	token                uint64
	view                 qt.Handle
	revision, generation uint64
}
type desktopResult struct {
	job     desktopJob
	event   DesktopEvent
	failure error
}
type desktopRecord struct {
	source     *OpenedSource
	handle     qt.Handle
	generation uint64
}
type desktopOwner struct {
	options   DesktopOptions
	client    *qt.Client
	pool      *worker.Pool
	governor  *worker.MemoryGovernor
	index     *OpenDocuments
	records   map[document.DocumentID]desktopRecord
	operation uint64
}

func (o *desktopOwner) nextContext(ctx context.Context) (context.Context, error) {
	if o.operation == math.MaxUint64 {
		return nil, ErrInvalid
	}
	o.operation++
	return worker.WithOperationID(ctx, o.operation), nil
}
func waitPoolReady(ctx context.Context, pool *worker.Pool) error {
	startup, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready := true
		for _, state := range pool.Snapshots() {
			if !state.Alive || state.Stalled {
				return worker.ErrIOStalled
			}
			ready = ready && state.Ready
		}
		if ready {
			return nil
		}
		select {
		case <-startup.Done():
			return startup.Err()
		case <-ticker.C:
		}
	}
}
func awaitDesktopMeasurement(ctx context.Context, future *worker.Future) (worker.CallResult, error) {
	for {
		select {
		case <-ctx.Done():
			return worker.CallResult{}, ctx.Err()
		case result := <-future.Result():
			return result, result.Err
		case _, ok := <-future.Events():
			if !ok {
				result := <-future.Result()
				return result, result.Err
			}
		}
	}
}
func (o *desktopOwner) reserve(ctx context.Context, screen bool) (*worker.MemoryLease, error) {
	if o.pool == nil {
		pool, err := worker.NewPool(o.options.WorkerExecutable, worker.DefaultIOPolicy())
		if err != nil {
			return nil, err
		}
		o.pool = pool
		if err = waitPoolReady(ctx, pool); err != nil {
			return nil, err
		}
	}
	ticket, err := o.pool.RequestMemory(ctx, o.operation)
	if err != nil {
		return nil, err
	}
	result, err := awaitDesktopMeasurement(ctx, ticket.Future)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if err = o.governor.AcceptMeasurement(result, now); err != nil {
		return nil, err
	}
	// Одна экранная порция 256 КиБ; запас включает UTF-16/layout native,
	// decoder/raw/RPC buffers и metadata. Полный файл не материализуется.
	peak := worker.PeakEstimate{Known: true, GoBuffers: 128 << 10, Queues: 256 << 10}
	if screen {
		peak = worker.PeakEstimate{Known: true, NativeText: 1 << 20, Layout: 1 << 20, Decode: 256 << 10, GoBuffers: 1 << 20, Queues: 1 << 20}
	}
	return o.governor.Reserve(ctx, worker.ViewportRole, worker.Browsing, peak, now)
}
func (o *desktopOwner) request(record desktopRecord, kind uint32) qt.Request {
	state := record.source.Document.Snapshot()
	return qt.Request{Kind: kind, View: record.handle, DocumentID: uint64(state.ID), ExpectedRevision: uint64(state.Revision), WindowGeneration: record.generation}
}
func (o *desktopOwner) open(ctx context.Context, job desktopJob) (event DesktopEvent, failure error) {
	lease, err := o.reserve(ctx, false)
	if err != nil {
		return event, err
	}
	defer lease.Release()
	decision, err := o.index.Begin(ctx, worker.RemoteInspector{Pool: o.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}, OpenRequest{Path: job.path, BasePath: o.options.BasePath, ReadOnly: o.options.Startup.ReadOnly})
	if err != nil {
		return event, err
	}
	if decision.Existing != 0 {
		record, ok := o.records[decision.Existing]
		if !ok {
			return event, ErrInvalid
		}
		_, err = o.client.Call(ctx, o.request(record, qt.ShowViewCommand), nil)
		return DesktopEvent{Kind: "Activated", DocumentID: decision.Existing, Mode: document.Browse, ReadOnly: record.source.ReadOnlyRequested}, err
	}
	ticket := decision.Ticket
	committed := false
	defer func() {
		if !committed {
			failure = errors.Join(failure, ticket.Abort())
		}
	}()
	lease.Release()
	screenLease, err := o.reserve(ctx, true)
	if err != nil {
		return event, err
	}
	defer screenLease.Release()
	opened, err := ReadOpenedSource(ctx, o.pool, ticket, 256<<10)
	if err != nil {
		return event, err
	}
	state := opened.Document.Snapshot()
	reply, err := o.client.Call(ctx, qt.Request{Kind: qt.CreateBrowseCommand, DocumentID: uint64(state.ID), ExpectedRevision: 1, WindowGeneration: 1, Arg0: uint64(state.RootID)}, nil)
	if reply.View == 0 {
		return event, errors.Join(err, ErrInvalid)
	}
	record := desktopRecord{source: opened, handle: reply.View, generation: 1}
	// Сохраняем owner даже при Cancel после Create ACK для последующего Dispose.
	o.records[state.ID] = record
	defer func() {
		if !committed {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, closeErr := o.client.Call(cleanup, o.request(record, qt.DisposeViewCommand), nil)
			failure = errors.Join(failure, closeErr)
			if closeErr == nil {
				delete(o.records, state.ID)
			}
		}
	}()
	if err != nil {
		return event, err
	}
	request := o.request(record, qt.BeginPageCommand)
	request.WindowGeneration = opened.Page.WindowGeneration
	request.Arg0 = uint64(state.RootID)
	request.Arg1 = opened.Page.WindowMap.Length
	begun, beginError := o.client.Call(ctx, request, nil)
	if begun.RequestID != 0 && begun.Status == qt.OK {
		record.generation = request.WindowGeneration
		o.records[state.ID] = record
	}
	if beginError != nil {
		return event, beginError
	}
	offset := uint64(0)
	for _, fragment := range opened.Page.Fragments {
		line := uint64(0)
		if fragment.OriginalLine.Number.Known {
			line = fragment.OriginalLine.Number.Value
		}
		flags := uint64(0)
		if fragment.ContinuesBefore {
			flags |= 1
		}
		if fragment.ContinuesAfter {
			flags |= 2
		}
		if fragment.Synthetic {
			flags |= 4
		}
		payload, err := qt.BrowseFragmentPayload(line, offset, flags, fragment.Text)
		if err != nil {
			return event, err
		}
		if _, err = o.client.Call(ctx, o.request(record, qt.AppendFragmentCommand), payload); err != nil {
			return event, err
		}
		offset += uint64(len(fragment.Text))
	}
	if _, err = o.client.Call(ctx, o.request(record, qt.FinishPageCommand), nil); err != nil {
		return event, err
	}
	payload, err := (qt.TabState{Title: filepath.Base(opened.Source.Path), Format: state.Format, Mode: document.Browse, ReadOnly: true, Line: document.Count{Value: 1, Known: true}, Column: document.Count{Value: 1, Known: true}}).Payload()
	if err != nil {
		return event, err
	}
	request = o.request(record, qt.SetTabStateCommand)
	request.Arg0 = uint64(1) << qt.CloseTabAction
	if _, err = o.client.Call(ctx, request, payload); err != nil {
		return event, err
	}
	if _, err = o.client.Call(ctx, o.request(record, qt.ShowViewCommand), nil); err != nil {
		return event, err
	}
	if err = ticket.Complete(state.ID); err != nil {
		return event, err
	}
	committed = true
	// Native уже владеет своей ограниченной копией; Go не хранит дубликат экрана.
	opened.Page.Fragments = nil
	opened.Page.WindowMap.Segments = nil
	return DesktopEvent{Kind: "Opened", DocumentID: state.ID, ReadOnly: opened.ReadOnlyRequested, Mode: document.Browse, Bytes: offset}, nil
}
func (o *desktopOwner) closeTab(ctx context.Context, job desktopJob) (DesktopEvent, error) {
	record, ok := o.records[document.DocumentID(job.document)]
	if !ok || record.handle != job.view {
		return DesktopEvent{}, document.ErrStale
	}
	request := o.request(record, qt.DisposeViewCommand)
	if request.ExpectedRevision != job.revision || request.WindowGeneration != job.generation {
		return DesktopEvent{}, document.ErrStale
	}
	if _, err := o.client.Call(ctx, request, nil); err != nil {
		return DesktopEvent{}, err
	}
	delete(o.records, document.DocumentID(job.document))
	if err := o.index.Forget(document.DocumentID(job.document)); err != nil {
		return DesktopEvent{}, err
	}
	return DesktopEvent{Kind: "Closed", DocumentID: document.DocumentID(job.document)}, nil
}
func (o *desktopOwner) shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, failure := o.client.Call(ctx, qt.Request{Kind: qt.CancelOpenCommand}, nil)
	for id, record := range o.records {
		_, err := o.client.Call(ctx, o.request(record, qt.DisposeViewCommand), nil)
		failure = errors.Join(failure, err)
		if err == nil {
			delete(o.records, id)
		}
	}
	if o.pool != nil {
		o.pool.Stop()
		failure = errors.Join(failure, o.pool.Wait(ctx))
	}
	return failure
}
func desktopNotice(err error) string {
	switch {
	case errors.Is(err, source.ErrInvalidEncoding), errors.Is(err, source.ErrBOM):
		return "Не удалось открыть: неверная или неподдерживаемая кодировка."
	case errors.Is(err, source.ErrStaleSource):
		return "Файл изменился во время открытия. Откройте его повторно."
	case errors.Is(err, worker.ErrNoMemory), errors.Is(err, worker.ErrUnproven), errors.Is(err, worker.ErrStaleMemory):
		return "Недостаточно подтверждённого ресурса для открытия. Освободите память и повторите."
	case errors.Is(err, worker.ErrResourceBlocked), errors.Is(err, worker.ErrIOStalled):
		return "Файловая операция не завершена. Требуется проверка её состояния."
	default:
		return "Не удалось открыть файл или выполнить действие. Проверьте путь и доступ."
	}
}

// RunDesktop — transport/control loop вне Qt-потока. Только один рабочий владелец
// выполняет I/O; Poll всегда продолжает принимать ACK, Close и ошибки. Native
// producer держит оставшиеся имена до OpenPathDone, CLI читает args по одному.
func RunDesktop(ctx context.Context, native *qt.Application, options DesktopOptions) (failure error) {
	if ctx == nil || native == nil || !filepath.IsAbs(options.BasePath) || !filepath.IsAbs(options.WorkerExecutable) {
		return ErrInvalid
	}
	governor, err := worker.NewMemoryGovernor(worker.DefaultBudget())
	if err != nil {
		return err
	}
	client := qt.NewClient(native)
	owner := &desktopOwner{options: options, client: client, governor: governor, index: NewOpenDocuments(), records: map[document.DocumentID]desktopRecord{}}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan desktopJob, 1)
	results := make(chan desktopResult, 1)
	finished := make(chan error, 1)
	go func() {
		err := Guard(0, Open, func() error {
			defer func() { cancel() }()
			for {
				select {
				case <-workCtx.Done():
					return nil
				case job := <-jobs:
					jobCtx, err := owner.nextContext(workCtx)
					started := time.Now()
					result := desktopResult{job: job}
					if err == nil {
						err = Guard(owner.operation, Open, func() error {
							var err error
							if job.action == qt.CloseTabAction {
								result.event, err = owner.closeTab(jobCtx, job)
							} else {
								result.event, err = owner.open(jobCtx, job)
							}
							return err
						})
					}
					result.failure = err
					result.event.Duration = time.Since(started)
					select {
					case results <- result:
					case <-workCtx.Done():
						return nil
					}
				}
			}
		})
		err = errors.Join(err, Guard(0, Shutdown, owner.shutdown))
		finished <- err
	}()
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	observe := func(event DesktopEvent) {
		if options.Observe != nil {
			options.Observe(event)
		}
	}
	closing, busy, transportFailed := false, false, false
	initial := 0
	var pending *desktopJob
	var controls []desktopJob
	var token uint64
	notice := ""
	var failedCount, openedCount uint64
	lastFailure := ""
	openDialog, enableOpen := false, true
	var stopped <-chan error = finished
	contextDone := ctx.Done()
	controlRequests := map[uint64]uint32{}
	for {
		select {
		case <-contextDone:
			closing = true
			cancel()
			contextDone = nil
		case err := <-stopped:
			failure = errors.Join(failure, err)
			observe(DesktopEvent{Kind: "Stopped"})
			return failure
		case result := <-results:
			busy = false
			if result.job.token != 0 {
				token = result.job.token
			}
			if result.failure != nil {
				failedCount++
				lastFailure = desktopNotice(result.failure)
				result.event.Kind = "Failed"
			} else {
				switch result.event.Kind {
				case "Opened":
					openedCount++
				case "Closed":
					if openedCount > 0 {
						openedCount--
					}
				}
			}
			notice = "Готово"
			if failedCount != 0 {
				notice = fmt.Sprintf("Вкладок: %d. Ошибок: %d. %s", openedCount, failedCount, lastFailure)
			}
			observe(result.event)
		case <-ticker.C:
			if !transportFailed {
				for i := 0; i < qt.QueueCapacity; i++ {
					event, ok, err := native.Poll()
					if err != nil {
						failure = errors.Join(failure, err)
						transportFailed = true
						closing = true
						cancel()
						break
					}
					if !ok {
						break
					}
					if event.Kind == qt.Acknowledged {
						if command, ok := controlRequests[event.RequestID]; ok {
							delete(controlRequests, event.RequestID)
							if event.Status != qt.OK && !(command == qt.OpenDialogCommand && event.Status == qt.Busy) {
								failure = errors.Join(failure, &qt.Error{Status: event.Status})
								closing = true
								cancel()
							}
						}
						client.Deliver(event)
						continue
					}
					if event.Kind == qt.OpenPathEvent {
						path, err := qt.DecodeOpenPath(event)
						if closing {
							continue
						}
						if err != nil {
							notice = desktopNotice(err)
							if event.Arg1 != 0 {
								token = event.Arg1
							}
							continue
						}
						if pending != nil {
							failure = ErrInvalid
							closing = true
							cancel()
							continue
						}
						pending = &desktopJob{path: path, token: event.Arg1}
						continue
					}
					if event.Payload != 0 {
						if err = qt.FreePayload(event.Payload); err != nil {
							failure = errors.Join(failure, err)
							closing = true
							cancel()
						}
					}
					if event.Kind != qt.ActionEvent {
						continue
					}
					if event.Arg0 == qt.CloseAction && event.View == 0 {
						closing = true
						cancel()
						continue
					}
					if closing {
						continue
					}
					switch event.Arg0 {
					case qt.OpenAction:
						openDialog = true
					case qt.CloseTabAction:
						if len(controls) < qt.QueueCapacity {
							controls = append(controls, desktopJob{action: event.Arg0, document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration})
						} else {
							notice = "Очередь действий занята. Повторите закрытие вкладки."
						}
					}
				}
			}
			if closing {
				continue
			}
			var request qt.Request
			var payload []byte
			kind := 0
			switch {
			case enableOpen:
				request = qt.Request{Kind: qt.GlobalActionsCommand, Arg0: uint64(1) << qt.OpenAction}
				kind = 1
			case token != 0:
				request = qt.Request{Kind: qt.OpenPathDoneCommand, Arg0: token}
				kind = 2
			case openDialog:
				request = qt.Request{Kind: qt.OpenDialogCommand}
				kind = 3
			case notice != "":
				request = qt.Request{Kind: qt.NoticeCommand}
				payload = []byte(notice)
				kind = 4
			}
			if kind != 0 {
				if receipt, err := client.Start(request, payload); err == nil {
					controlRequests[receipt.ID] = request.Kind
					switch kind {
					case 1:
						enableOpen = false
					case 2:
						token = 0
					case 3:
						openDialog = false
					case 4:
						notice = ""
					}
				} else if !qt.IsStatus(err, qt.Busy) {
					failure = errors.Join(failure, err)
					closing = true
					cancel()
				}
			}
			if !busy && !enableOpen {
				var job desktopJob
				ready := true
				switch {
				case len(controls) > 0:
					job = controls[0]
					controls = controls[1:]
				case pending != nil:
					job = *pending
					pending = nil
				case initial < len(options.Startup.Paths):
					job.path = options.Startup.Paths[initial]
					initial++
				default:
					ready = false
				}
				if ready {
					if job.action == 0 {
						notice = "Открытие файла…"
					}
					jobs <- job
					busy = true
				}
			}
		}
	}
}

// String не раскрывает опции/пути при обычной диагностике структуры.
func (o DesktopOptions) String() string {
	return fmt.Sprintf("DesktopOptions(files=%d)", len(o.Startup.Paths))
}

func (o DesktopOptions) GoString() string { return o.String() }
