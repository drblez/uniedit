package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopSearchSnapshot не содержит указателя на изменяемый desktopRecord.
// pin защищает protected root; path/format адресуют неизменённый Browse SourceRoot.
type desktopSearchSnapshot struct {
	root   SearchRootBinding
	path   string
	format document.Format
	pin    *document.RootSnapshot
}

// desktopSearchSet хранит один query и только последнюю durable metadata.
// Полные paths/results/ranges принадлежат дисковому cache generation.
type desktopSearchSet struct {
	// derived закрепляет readonly relation к уже готовому набору.
	derived *desktopDerived

	request             search.SearchRequest
	generation          uint64
	snapshots           map[document.DocumentID]desktopSearchSnapshot
	state               SearchRunState
	status              result.Completeness
	actuality           result.Actuality
	sequence            uint64
	ctx                 context.Context
	cancel              context.CancelFunc
	runCtx              context.Context
	runCancel           context.CancelFunc
	nativeLease         *worker.MemoryLease
	closing, writerDone bool
	readers             uint32
	// lastPublished ограничивает лишь частоту UI, durable checkpoints пишутся все.
	lastPublished time.Time
}

// desktopSearchResult передаёт безопасный terminal исход transport loop.
type desktopSearchResult struct {
	id      uint64
	status  result.Completeness
	failure error
}

// desktopSearches владеет двумя bounded goroutines: одним последовательным Bulk
// writer и одним readonly preview reader. Qt/desktop action actor I/O не выполняют.
type desktopSearches struct {
	pool                  *worker.Pool
	client                *qt.Client
	governor              *worker.MemoryGovernor
	path                  string
	executable            string
	maxWorking            uint64
	ctx                   context.Context
	cancel                context.CancelFunc
	queue                 chan *desktopSearchSet
	pages                 map[uint64]qt.ResultsRequest
	pageWake              chan struct{}
	finished              chan desktopSearchResult
	doneWriter, donePages chan error
	// mu защищает records/leases, nativeMu упорядочивает metadata и page sequence.
	mu       sync.Mutex
	nativeMu sync.Mutex
	// recoveryMu сериализует ConfirmInspection/Restart readonly/Bulk поколений.
	recoveryMu            sync.Mutex
	sets                  map[uint64]*desktopSearchSet
	active                *desktopSearchSet
	heldPins              []*document.RootSnapshot
	heldLeases            []*worker.MemoryLease
	operation, generation atomic.Uint64
}

// newDesktopSearches создаёт контроллер после запуска pool. Caller обязан Close
// после critical State checkpoint, до Pool.Stop/Wait и освобождения root generations.
func newDesktopSearches(o *desktopOwner) *desktopSearches {
	ctx, cancel := context.WithCancel(context.WithoutCancel(o.running))
	c := &desktopSearches{pool: o.pool, client: o.client, governor: o.governor, path: o.options.StatePath, maxWorking: o.options.MaxWorkingBytes, ctx: ctx, cancel: cancel, queue: make(chan *desktopSearchSet, 4), pages: make(map[uint64]qt.ResultsRequest), pageWake: make(chan struct{}, 1), finished: o.searchResults, doneWriter: make(chan error, 1), donePages: make(chan error, 1), sets: make(map[uint64]*desktopSearchSet)}
	c.operation.Store(uint64(1) << 60)
	c.executable = o.options.WorkerExecutable
	c.generation.Store(o.namespace ^ (uint64(1) << 60))
	go func() { c.doneWriter <- Guard(0, Search, c.writerLoop) }()
	go func() { c.donePages <- Guard(0, Search, c.pageLoop) }()
	return c
}

// context выдаёт уникальный worker operation ID без обращения к action actor.
func (c *desktopSearches) context(parent context.Context) context.Context {
	return worker.WithOperationID(parent, c.operation.Add(1))
}

// measure допускает только наблюдённый aggregate peak, сохраняя foreground резерв.
func (c *desktopSearches) measure(ctx context.Context, role worker.Role, bytes uint64) (*worker.MemoryLease, error) {
	if c.maxWorking != 0 && bytes > c.maxWorking {
		return nil, worker.ErrNoMemory
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Измерение выполняет общий State owner: отмена поиска не отменяет его RPC.
		memoryCtx, memoryCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		stopCleanup := context.AfterFunc(memoryCtx, memoryCancel)
		ticket, err := c.pool.RequestMemory(memoryCtx, c.operation.Add(1))
		if errors.Is(err, worker.ErrBusy) {
			stopCleanup()
			memoryCancel()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
			continue
		}
		if err != nil {
			stopCleanup()
			memoryCancel()
			return nil, err
		}
		measurement, err := awaitDesktopMeasurement(ctx, ticket.Future)
		// После Cancel сам измерительный RPC доживает до собственного срока:
		// его timeout не привязан к поиску и не убивает общий State owner.
		if ctx.Err() == nil {
			stopCleanup()
			memoryCancel()
		}
		if err != nil {
			return nil, err
		}
		if err = c.governor.AcceptMeasurement(measurement, time.Now()); err != nil {
			return nil, err
		}
		return c.governor.Reserve(ctx, role, worker.Editing, worker.PeakEstimate{Known: true, GoBuffers: bytes}, time.Now())
	}
}

// unsafeOwner проверяет физический исход, не обещая отменяемость зависшего I/O.
func (c *desktopSearches) unsafeOwner() bool {
	for _, state := range c.pool.Snapshots() {
		if state.Alive && (state.Stalled || state.IO.ResourceBlocked || !state.IO.CancelledAt.IsZero()) && !state.WaitConfirmed {
			return true
		}
	}
	return false
}

// release сохраняет RAM credit до подтверждения старого owner при IOStalled.
func (c *desktopSearches) release(lease *worker.MemoryLease) {
	if lease == nil {
		return
	}
	if c.unsafeOwner() {
		c.mu.Lock()
		c.heldLeases = append(c.heldLeases, lease)
		c.mu.Unlock()
		return
	}
	lease.Release()
}

// releasePins не удаляет поколения, которыми ещё может пользоваться старый owner.
func (c *desktopSearches) releasePins(set *desktopSearchSet) {
	unsafe := c.unsafeOwner()
	for _, snapshot := range set.snapshots {
		if snapshot.pin != nil {
			if unsafe {
				c.mu.Lock()
				c.heldPins = append(c.heldPins, snapshot.pin)
				c.mu.Unlock()
			} else {
				_ = snapshot.pin.Close()
			}
		}
	}
	set.snapshots = nil
}

// metadataLocked копирует только численные UI поля; caller удерживает mu.
func (c *desktopSearches) metadataLocked(set *desktopSearchSet) qt.ResultsState {
	completeness := uint8(5)
	switch set.status {
	case result.Queued:
		completeness = 1
	case result.Running:
		completeness = 2
	case result.Completed:
		completeness = 3
	case result.Cancelled:
		completeness = 4
	case result.Failed:
		completeness = 6
	}
	actuality := uint8(1)
	if set.actuality == result.Stale {
		actuality = 2
	}
	label := "Текущий буфер"
	if set.request.Scope == search.OpenedScope {
		label = "Открытые буферы"
	} else if set.request.Scope == search.DirectoryScope {
		label = "Файлы на диске"
	}
	if set.derived != nil {
		label = fmt.Sprintf("Фильтр набора %d", set.derived.state.Identity.SetID)
	}
	return qt.ResultsState{ID: set.request.ID, Generation: set.generation, Sequence: set.sequence, Rows: set.state.Boundary.Rows, Matches: set.state.Boundary.Matches, Sources: set.state.Ledger.Sources, Skips: set.state.Ledger.Skips, Completeness: completeness, Actuality: actuality, Title: fmt.Sprintf("%d · %s", set.request.ID, label)}
}

// call повторяет только отказ очереди до Submit, не неопределённый native side effect.
func (c *desktopSearches) call(ctx context.Context, request qt.Request, bytes []byte) (qt.Event, error) {
	for {
		event, err := c.client.Call(ctx, request, bytes)
		if !qt.IsStatus(err, qt.Busy) {
			return event, err
		}
		select {
		case <-ctx.Done():
			return qt.Event{}, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// publish сериализует sequence/metadata с preview delivery, не удерживая records mu при I/O.
func (c *desktopSearches) publish(ctx context.Context, set *desktopSearchSet, state *SearchRunState, status result.Completeness) error {
	c.nativeMu.Lock()
	defer c.nativeMu.Unlock()
	c.mu.Lock()
	// Пропущенный кадр не меняет видимые state/sequence: preview и экспорт
	// продолжают читать ровно тот frozen prefix, который уже получил Qt.
	if status == result.Running && set.status == result.Running && time.Since(set.lastPublished) < time.Second/30 {
		c.mu.Unlock()
		return ctx.Err()
	}
	if state != nil {
		set.state = *state
	}
	set.status = status
	if set.sequence == math.MaxUint64 {
		c.mu.Unlock()
		return ErrInvalid
	}
	set.sequence++
	set.lastPublished = time.Now()
	metadata := c.metadataLocked(set)
	closing := set.closing
	c.mu.Unlock()
	if closing {
		return nil
	}
	bytes, err := qt.ResultsStatePayload(metadata)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, qt.Request{Kind: qt.ResultsStateCommand}, bytes)
	return err
}

// start передаёт snapshot pins writer; при ошибке владение остаётся caller.
func (c *desktopSearches) start(ctx context.Context, request search.SearchRequest, snapshots map[document.DocumentID]desktopSearchSnapshot) error {
	return c.startTask(ctx, request, snapshots, nil)
}

// startTask публикует обычный либо derived run до передачи единственному writer.
func (c *desktopSearches) startTask(ctx context.Context, request search.SearchRequest, snapshots map[document.DocumentID]desktopSearchSnapshot, derived *desktopDerived) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	copy, err := request.Snapshot()
	if err != nil {
		return err
	}
	retained, err := document.Add64(uint64(len(request.Pattern)), uint64(len(request.Directory)))
	if err != nil || retained > (math.MaxUint64-(2<<20))/4 {
		return worker.ErrNoMemory
	}
	retainedBytes := (uint64(2) << 20) + retained*4
	if uint64(len(request.Versions)) > (math.MaxUint64-retainedBytes)/4096 {
		return worker.ErrNoMemory
	}
	retainedBytes += uint64(len(request.Versions)) * 4096
	lease, err := c.measure(ctx, worker.ViewportRole, retainedBytes)
	if err != nil {
		return err
	}
	setCtx, cancel := context.WithCancel(c.ctx)
	runCtx, runCancel := context.WithCancel(setCtx)
	set := &desktopSearchSet{derived: derived, request: copy, generation: c.generation.Add(1), snapshots: snapshots, status: result.Queued, actuality: result.Current, ctx: setCtx, cancel: cancel, runCtx: runCtx, runCancel: runCancel, nativeLease: lease}
	if set.generation == 0 || set.generation == math.MaxUint64 {
		cancel()
		lease.Release()
		return ErrInvalid
	}
	c.nativeMu.Lock()
	c.mu.Lock()
	if _, exists := c.sets[request.ID]; exists {
		c.mu.Unlock()
		c.nativeMu.Unlock()
		cancel()
		lease.Release()
		return ErrInvalid
	}
	if len(c.queue) == cap(c.queue) {
		c.mu.Unlock()
		c.nativeMu.Unlock()
		cancel()
		lease.Release()
		return worker.ErrBusy
	}
	c.sets[request.ID] = set
	set.sequence = 1
	metadata := c.metadataLocked(set)
	c.mu.Unlock()
	bytes, err := qt.ResultsStatePayload(metadata)
	if err == nil {
		_, err = c.call(ctx, qt.Request{Kind: qt.ResultsStateCommand}, bytes)
	}
	if err != nil {
		c.mu.Lock()
		delete(c.sets, request.ID)
		c.mu.Unlock()
		c.nativeMu.Unlock()
		cancel()
		lease.Release()
		return err
	}
	c.queue <- set
	c.nativeMu.Unlock()
	return nil
}

// writerLoop обслуживает максимум один full-search run; queued pins освобождаются при Close.
func (c *desktopSearches) writerLoop() error {
	defer func() {
		for {
			select {
			case set := <-c.queue:
				set.cancel()
				c.releasePins(set)
				c.mu.Lock()
				set.writerDone = true
				c.mu.Unlock()
			default:
				return
			}
		}
	}()
	for {
		select {
		case <-c.ctx.Done():
			return nil
		case set := <-c.queue:
			c.mu.Lock()
			c.active = set
			c.mu.Unlock()
			quiescent := true
			err := Guard(set.request.ID, Search, func() error {
				releaseBulk, err := c.pool.AcquireBulk(c.context(set.runCtx), true)
				if err != nil {
					return err
				}
				defer releaseBulk()
				quiescent = false
				failure := c.run(set)
				// Export не получает Bulk slot между завершением поиска и его
				// quarantine/Wait: все writable capabilities принадлежат этому run.
				recovered := c.recoverSearchOwners(failure != nil)
				quiescent = recovered == nil
				return errors.Join(failure, recovered)
			})
			status := result.Incomplete
			c.mu.Lock()
			if err == nil && set.state.Completed && set.state.Ledger.Skips == 0 {
				status = result.Completed
			} else if set.runCtx.Err() != nil && quiescent {
				status = result.Cancelled
			} else if errors.Is(err, search.ErrInvalid) {
				status = result.Failed
			}
			if err == nil && set.derived != nil {
				status = set.derived.status
			}
			set.writerDone = true
			c.active = nil
			c.mu.Unlock()
			c.releasePins(set)
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), time.Second)
			_ = c.publish(c.context(cleanup), set, nil, status)
			cancel()
			c.collectClosed()
			select {
			case c.finished <- desktopSearchResult{set.request.ID, status, err}:
			case <-c.ctx.Done():
			}
		}
	}
}

// run владеет девятью writable cache files до Close/Wait; readonly previews
// открываются другим worker и не ожидают непрерываемый regexp на Bulk.
func (c *desktopSearches) run(set *desktopSearchSet) (failure error) {
	ctx := c.context(set.runCtx)
	baseBytes := uint64(14 << 20)
	if set.derived != nil {
		baseBytes = 26 << 20
	}
	base, err := c.measure(ctx, worker.BulkRole, baseBytes)
	if err != nil {
		return err
	}
	defer c.release(base)
	var directory *worker.RemoteDirectory
	var files [9]*worker.RemoteFile
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		for i := len(files) - 1; i >= 0; i-- {
			if files[i] != nil {
				failure = errors.Join(failure, files[i].Close(cleanup))
			}
		}
		if directory != nil {
			failure = errors.Join(failure, directory.Close(cleanup))
		}
	}()
	directory, err = c.pool.OpenRootForRole(ctx, worker.BulkRole, c.path, []worker.ResourceKey{{Generation: set.generation}})
	if err != nil {
		return err
	}
	for i := range files {
		files[i], err = directory.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: set.generation}, platform.CreateNew)
		if err != nil {
			return err
		}
	}
	query, err := search.QueryHash(set.request, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		return err
	}
	identity := result.Identity{SetID: set.request.ID, Generation: set.generation, QuerySHA256: query}
	store, err := result.Create(ctx, result.Backends{Metadata: files[0], Payload: files[1], Index: files[2]}, identity)
	if err != nil {
		return err
	}
	journal, err := OpenSearchRunJournal(ctx, files[3])
	if err != nil {
		return err
	}
	ledger, err := result.CreateLedger(ctx, files[4], files[5], identity)
	if err != nil {
		return err
	}
	if set.derived != nil {
		return c.materializeDerived(ctx, set, store, ledger, journal, directory)
	}
	queue, err := search.CreatePathQueue(ctx, files[6], query)
	if err != nil {
		return err
	}
	var admissionMu sync.Mutex
	held := uint64(14 << 20)
	admit := func(ctx context.Context, bytes uint64) (func(), error) {
		admissionMu.Lock()
		if bytes > math.MaxUint64-held || c.maxWorking != 0 && bytes > c.maxWorking-held {
			admissionMu.Unlock()
			return nil, worker.ErrNoMemory
		}
		held += bytes
		admissionMu.Unlock()
		lease, err := c.measure(ctx, worker.BulkRole, bytes)
		if err != nil {
			admissionMu.Lock()
			held -= bytes
			admissionMu.Unlock()
			return nil, err
		}
		return func() { c.release(lease); admissionMu.Lock(); held -= bytes; admissionMu.Unlock() }, nil
	}
	scanner, err := NewSearchScanner(ctx, set.request, files[8], files[7], admit)
	if err != nil {
		return err
	}
	defer scanner.Close()
	if err = files[7].Sync(ctx); err != nil {
		return err
	}
	if err = directory.SyncCache(ctx); err != nil {
		return err
	}
	runner := SearchScopeRunner{Resolve: func(target search.SearchTarget) (search.SearchTarget, error) {
		if set.request.Scope != search.DirectoryScope {
			snapshot, ok := set.snapshots[target.Version.DocumentID]
			if !ok {
				return target, ErrInvalid
			}
			if snapshot.path != "" {
				target.Path = snapshot.path
			}
		}
		return target, nil
	}, GroupCommits: true, Request: set.request, Store: store, Ledger: ledger, Journal: journal, Scanner: scanner, Walker: &worker.DirectoryWalker{Pool: c.pool, Queue: queue, ExcludedRoots: []string{c.path}}, Published: func(state SearchRunState) error { return c.publish(ctx, set, &state, result.Running) }, Open: func(ctx context.Context, target search.SearchTarget, id uint64) (*SearchInput, error) {
		if set.request.Scope == search.DirectoryScope {
			return OpenSearchFile(ctx, c.pool, target, document.RootID(id), set.request.DirectoryFormat, files[8])
		}
		snapshot, ok := set.snapshots[target.Version.DocumentID]
		if !ok {
			return nil, ErrInvalid
		}
		if snapshot.path != "" {
			target.Path = snapshot.path
			return OpenSearchFile(ctx, c.pool, target, target.Version.RootID, &snapshot.format, files[8])
		}
		return OpenSearchRoot(ctx, c.pool, c.path, snapshot.root, files[8])
	}}
	report, err := runner.Run(ctx)
	c.mu.Lock()
	if report.State.Schema != 0 {
		set.state = report.State
	}
	if set.actuality != result.Stale {
		set.actuality = report.Actuality
	}
	c.mu.Unlock()
	return err
}

// requestPage сохраняет не более одного pending запроса на допущенный набор.
// Число entries ограничено records/их RAM leases, а не числом результатов.
func (c *desktopSearches) requestPage(request qt.ResultsRequest) error {
	c.mu.Lock()
	set := c.sets[request.ID]
	if set == nil || set.closing || set.generation != request.Generation || set.sequence != request.Sequence {
		c.mu.Unlock()
		return nil
	}
	c.pages[request.ID] = request
	c.mu.Unlock()
	select {
	case c.pageWake <- struct{}{}:
	default:
	}
	return nil
}

// pageLoop владеет единственным readonly reader, независимо от Bulk writer.
func (c *desktopSearches) pageLoop() error {
	for {
		select {
		case <-c.ctx.Done():
			return nil
		case <-c.pageWake:
			for {
				c.mu.Lock()
				var request qt.ResultsRequest
				found := false
				for id, pending := range c.pages {
					request = pending
					delete(c.pages, id)
					found = true
					break
				}
				c.mu.Unlock()
				if !found {
					c.collectClosed()
					break
				}
				err := Guard(request.ID, Search, func() error { return c.page(request) })
				c.collectClosed()
				if err != nil && !errors.Is(err, context.Canceled) && !qt.IsStatus(err, qt.StaleRevision) && !qt.IsStatus(err, qt.StaleHandle) {
					select {
					case c.finished <- desktopSearchResult{request.ID, result.Incomplete, err}:
					case <-c.ctx.Done():
						return nil
					}
				}
			}
		}
	}
}

// page проверяет ту же опубликованную sequence до I/O и до native применения.
func (c *desktopSearches) page(request qt.ResultsRequest) (failure error) {
	c.nativeMu.Lock()
	defer c.nativeMu.Unlock()
	c.mu.Lock()
	set := c.sets[request.ID]
	if set == nil || set.closing || set.generation != request.Generation || set.sequence != request.Sequence || set.state.Schema == 0 || request.First >= set.state.Boundary.Rows {
		c.mu.Unlock()
		return nil
	}
	set.readers++
	state := set.state
	metadata := c.metadataLocked(set)
	c.mu.Unlock()
	defer func() { c.mu.Lock(); set.readers--; c.mu.Unlock() }()
	ctx := c.context(set.ctx)
	lease, err := c.measure(ctx, worker.ViewportRole, 12<<20)
	if err != nil {
		return err
	}
	defer c.release(lease)
	directory, err := c.pool.OpenRootForRole(ctx, worker.ViewportRole, c.path, []worker.ResourceKey{{Generation: set.generation}})
	if directory != nil {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			failure = errors.Join(failure, directory.Close(cleanup))
		}()
	}
	if err != nil {
		return err
	}
	objects := make([]document.PageBackend, 6)
	for i := range objects {
		if i == 3 {
			continue
		}
		object, err := directory.Object(platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: set.generation}, false)
		if err != nil {
			return err
		}
		objects[i] = object
	}
	store, err := result.OpenAtBoundary(ctx, result.Backends{Metadata: objects[0], Payload: objects[1], Index: objects[2]}, state.Identity, state.Boundary.IndexBytes, state.Boundary.Rows)
	if err != nil {
		return err
	}
	ledger, err := result.OpenLedgerAt(ctx, objects[4], objects[5], state.Identity, state.Ledger)
	if err != nil {
		return err
	}
	bytes, err := (ResultPageReader{Store: store, Ledger: ledger}).Page(ctx, metadata, request.First, request.Count)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, qt.Request{Kind: qt.ResultsPageCommand}, bytes)
	return err
}

// cancelActive не закрывает set lifetime: найденное остаётся читаемым после Cancel.
func (c *desktopSearches) cancelActive() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.active != nil {
		c.active.runCancel()
	}
	c.mu.Unlock()
}

// closeSet только ставит отмену; native вкладка удаляется после выхода writer/readers.
func (c *desktopSearches) closeSet(request qt.ResultsRequest) error {
	c.mu.Lock()
	set := c.sets[request.ID]
	if set == nil || set.generation != request.Generation {
		c.mu.Unlock()
		return nil
	}
	set.closing = true
	set.cancel()
	set.runCancel()
	delete(c.pages, request.ID)
	c.mu.Unlock()
	select {
	case c.pageWake <- struct{}{}:
	default:
	}
	return nil
}

// collectClosed освобождает только native preview, не чужие/экспортные cache files.
func (c *desktopSearches) collectClosed() {
	c.nativeMu.Lock()
	defer c.nativeMu.Unlock()
	c.mu.Lock()
	var closed []*desktopSearchSet
	for id, set := range c.sets {
		if set.closing && set.writerDone && set.readers == 0 {
			closed = append(closed, set)
			delete(c.sets, id)
		}
	}
	c.mu.Unlock()
	for _, set := range closed {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), time.Second)
		_, err := c.call(c.context(ctx), qt.Request{Kind: qt.ResultsCloseCommand, Arg0: set.request.ID, Arg1: set.generation}, nil)
		cancel()
		if err == nil || qt.IsStatus(err, qt.StaleHandle) {
			set.nativeLease.Release()
		} else {
			c.mu.Lock()
			c.heldLeases = append(c.heldLeases, set.nativeLease)
			c.mu.Unlock()
		}
	}
}

// Close отменяет оба coordinator, ожидает их завершение и закрывает native sets.
// ctx задаёт конечный drain; ошибка не снимает root/RAM refs живого IOStalled owner.
func (c *desktopSearches) Close(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.cancel()
	var failure error
	for _, done := range []<-chan error{c.doneWriter, c.donePages} {
		select {
		case err := <-done:
			failure = errors.Join(failure, err)
		case <-ctx.Done():
			return errors.Join(failure, ctx.Err())
		}
	}
	c.mu.Lock()
	for _, set := range c.sets {
		set.closing = true
		set.writerDone = true
		set.cancel()
	}
	c.mu.Unlock()
	c.collectClosed()
	if !c.unsafeOwner() {
		c.releaseExited()
	}
	return failure
}

// recoverSearchOwners обследует только завершённые readonly owners: они не
// могли изменить пользовательские bytes. Оpaque handles прошлого поколения
// больше не выдаются; файлы/payload не удаляются. State worker не перезапускается.
// Вызывающий удерживает exclusive Bulk lease до выхода и нового Ready всех owners.
func (c *desktopSearches) recoverSearchOwners(failed bool) error {
	c.recoveryMu.Lock()
	defer c.recoveryMu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), time.Second)
	defer cancel()
	if _, err := c.pool.RecoverReadOnly(ctx, c.executable); err != nil {
		return err
	}
	if err := c.recoverBulk(ctx, failed); err != nil {
		return err
	}
	if err := waitPoolReady(ctx, c.pool); err != nil {
		return err
	}
	if !c.unsafeOwner() {
		c.releaseExited()
	}
	return nil
}

// recoverBulk создаёт новый физический owner только после настоящего выхода и
// Wait. Поисковые CacheObject прошлого поколения сохраняются в quarantine,
// append/unlink хвоста не выполняются. Возможные private pins/checkpoints экспорта
// тоже не очищаются: его публикация обследуется только отдельным recovery протоколом.
// Readonly prefix проверяется OpenAtBoundary; State/WAL worker не перезапускается.
func (c *desktopSearches) recoverBulk(ctx context.Context, failed bool) error {
	state := c.pool.Snapshots()[0]
	if state.Alive && !failed {
		return nil
	}
	generation, err := c.pool.SlotGeneration(1)
	if err != nil {
		return err
	}
	if state.Alive {
		// После неопределённого Close/Cancel private cache generation целиком
		// остаётся quarantine. Stop/Wait закрывает fd, не повторяет записи/cleanup.
		if err = c.pool.StopWorker(1, generation); err != nil {
			return err
		}
	}
	if err = c.pool.WaitWorker(ctx, 1, generation); err != nil {
		return errors.Join(worker.ErrResourceBlocked, err)
	}
	if err = c.pool.ConfirmInspection(1, generation); err != nil {
		return err
	}
	if err = c.pool.RestartSlot(1, generation, c.executable, worker.DefaultIOPolicy()); err != nil {
		return err
	}
	return waitPoolReady(ctx, c.pool)
}

// releaseExited вызывается после подтверждённого Wait завершавшихся owners либо
// всего Pool; здоровые новые процессы не владеют прежними leases. Файлы не удаляет.
func (c *desktopSearches) releaseExited() {
	c.mu.Lock()
	pins, leases := c.heldPins, c.heldLeases
	c.heldPins = nil
	c.heldLeases = nil
	c.mu.Unlock()
	for _, pin := range pins {
		_ = pin.Close()
	}
	for _, lease := range leases {
		lease.Release()
	}
}
