package app

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopExportJob хранит frozen prefix и один bounded native выбор. Для recovery
// достаточно ID: plan/выбор/ledger читаются из private файлов заново.
type desktopExportJob struct {
	plan     result.ExportPlan
	selected []uint64
	// rangeFirst/rangeCount выбирают uint64 диапазон без массива в RAM.
	rangeFirst, rangeCount  uint64
	copy, existing, discard bool
	token                   uint64
	// conflictOffer отличает предложение нового пути от нехватки clipboard RAM.
	conflictOffer bool
	// ctx/cancel задаются до enqueue: Cancel действует и во время ожидания Bulk.
	ctx    context.Context
	cancel context.CancelFunc
}

// selectionCount возвращает количество ID, не обходя диапазон/дисковые строки.
func (j desktopExportJob) selectionCount() uint64 {
	if j.rangeCount > 0 {
		return j.rangeCount
	}
	return uint64(len(j.selected))
}

// selection потоково выдаёт ordered ID с отменой, без ограничения размера выбора.
func (j desktopExportJob) selection(ctx context.Context, emit func(uint64) error) error {
	for ordinal := uint64(0); ordinal < j.selectionCount(); ordinal++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := j.rangeFirst + ordinal
		if j.rangeCount == 0 {
			id = j.selected[ordinal]
		}
		if err := emit(id); err != nil {
			return err
		}
	}
	return nil
}

// desktopExportResult содержит исход без текста документа; fallback сохраняет
// тот же prefix при предложении файлового экспорта после resource отказа clipboard.
type desktopExportResult struct {
	id       uint64
	failure  error
	fallback *desktopExportJob
	notice   string
}

// errExportAbandoned означает явный отказ при непроверяемой подготовке. Неизвестные
// участники не удаляются; registry pin снят только после exclusive OS lock.
var errExportAbandoned = errors.New("удержание экспорта снято, непроверенные участники сохранены")

// desktopExports сериализует registry/target операции вне action actor и GUI.
// Очередь bounded; OS lock сеанса удерживается State owner до Close/Wait.
type desktopExports struct {
	searches    *desktopSearches
	ctx         context.Context
	cancel      context.CancelFunc
	queue       chan desktopExportJob
	finished    chan desktopExportResult
	done        chan error
	progress    chan DesktopEvent
	mu          sync.Mutex
	active      context.CancelFunc
	queued      context.CancelFunc
	queuedToken uint64
}

// newDesktopExports запускает одного владельца экспорта после OS session lock.
func newDesktopExports(c *desktopSearches, finished chan desktopExportResult, progress chan DesktopEvent) *desktopExports {
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.ctx))
	e := &desktopExports{searches: c, ctx: ctx, cancel: cancel, queue: make(chan desktopExportJob, 1), finished: finished, done: make(chan error, 1), progress: progress}
	go func() { e.done <- Guard(0, Search, e.loop) }()
	return e
}

// submit допускает только одну ожидающую операцию, не теряя durable recovery.
func (e *desktopExports) submit(ctx context.Context, job desktopExportJob) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	job.ctx, job.cancel = context.WithCancel(e.ctx)
	job.token = e.searches.operation.Add(1)
	select {
	case <-ctx.Done():
		job.cancel()
		return ctx.Err()
	case <-e.ctx.Done():
		job.cancel()
		return e.ctx.Err()
	case e.queue <- job:
		e.queued = job.cancel
		e.queuedToken = job.token
		return nil
	default:
		job.cancel()
		return worker.ErrBusy
	}
}

// cancelActive прерывает только текущую работу; сохранённый pin остаётся на диске.
func (e *desktopExports) cancelActive() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active != nil {
		e.active()
	}
	if e.queued != nil {
		e.queued()
	}
}

// Close отменяет цикл и ждёт физического завершения bounded cleanup в пределах ctx.
func (e *desktopExports) Close(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.cancel()
	e.cancelActive()
	select {
	case err := <-e.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// loop не связывает lifetime экспорта с закрытием панели или исходного документа.
func (e *desktopExports) loop() error {
	for {
		select {
		case <-e.ctx.Done():
			return nil
		case job := <-e.queue:
			e.mu.Lock()
			e.active = job.cancel
			if e.queuedToken == job.token {
				e.queued = nil
			}
			e.mu.Unlock()
			id, err := e.run(e.searches.context(job.ctx), job)
			job.cancel()
			e.mu.Lock()
			e.active = nil
			e.mu.Unlock()
			out := desktopExportResult{id: id, failure: err}
			if errors.Is(err, errExportAbandoned) {
				out.failure = nil
				out.notice = "Экспорт отброшен. Непроверенные временные данные сохранены для обследования; удержание результатов снято."
			}
			// Недопустимые байты в копируемых результатах (source.ErrInvalidEncoding
			// прохода измерения) не переводят копирование в файловый экспорт: условие
			// ниже выбирает только нехватку ресурса. Сообщение лишь предлагает экспорт.
			if job.copy && errors.Is(err, source.ErrInvalidEncoding) {
				out.notice = "Результаты содержат недопустимые байты; передать их в буфер обмена как текст без потери байтов нельзя. Используйте экспорт результатов в файл."
			}
			if job.copy && (errors.Is(err, worker.ErrNoMemory) || qt.IsStatus(err, qt.Resource)) {
				job.copy = false
				out.fallback = &job
			}
			if !job.copy && !job.existing && errors.Is(err, platform.ErrExportTargetConflict) {
				job.conflictOffer = true
				out.fallback = &job
			}
			select {
			case e.finished <- out:
			case <-e.ctx.Done():
				return nil
			}
		}
	}
}

// createExportObject закрепляет новое имя через Bulk-совместимый SyncCache.
// В отличие от OpenOrCreate имя never reused; неизвестный Close оставляет owner
// под надзором worker и не разрешает удаление файла по одному имени.
func createExportObject(ctx context.Context, d *worker.RemoteDirectory, name platform.ObjectName) (*worker.Object, error) {
	f, err := d.OpenObject(ctx, name, platform.CreateNew)
	if f != nil {
		if err == nil {
			err = f.Sync(ctx)
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		err = errors.Join(err, f.Close(cleanup))
		stop()
	}
	if err != nil {
		return nil, err
	}
	if err = d.SyncCache(ctx); err != nil {
		return nil, err
	}
	return d.Object(name, true)
}

// exportObject адресует private файл одного export ID/метаданных поколения.
func exportObject(d *worker.RemoteDirectory, id, generation uint64, writable bool) (*worker.Object, error) {
	return d.Object(platform.ObjectName{Kind: platform.ExportObject, ID: id, Generation: generation}, writable)
}

// openExportStore не читает текущий root/путь источника: только сохранённый prefix.
func openExportStore(ctx context.Context, d *worker.RemoteDirectory, plan result.ExportPlan) (*result.Store, *result.Ledger, error) {
	var files [6]document.PageBackend
	for i := range files {
		if i == 3 {
			continue
		}
		f, err := d.Object(platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: plan.Store.Generation}, false)
		if err != nil {
			return nil, nil, err
		}
		files[i] = f
	}
	s, err := result.OpenAtBoundary(ctx, result.Backends{Metadata: files[0], Payload: files[1], Index: files[2]}, plan.Store, plan.Boundary.IndexBytes, plan.Boundary.Rows)
	if err != nil {
		return nil, nil, err
	}
	l, err := result.OpenLedgerAt(ctx, files[4], files[5], plan.Store, plan.SourceLedger)
	return s, l, err
}

// writeExportDefinition синхронизирует UEXP до создания внешнего temp.
func writeExportDefinition(ctx context.Context, file document.PageBackend, plan result.ExportPlan) error {
	data, err := result.EncodeExportPlan(plan)
	if err != nil {
		return err
	}
	for offset := 0; offset < len(data); {
		end := min(len(data), offset+(64<<10))
		n, err := file.WriteAt(ctx, data[offset:end], int64(offset))
		if err != nil {
			return err
		}
		if n != end-offset {
			return io.ErrShortWrite
		}
		offset = end
	}
	return file.Sync(ctx)
}

// run удерживает Bulk priority, RAM credit и exclusive target lease до Close.
func (e *desktopExports) run(ctx context.Context, job desktopExportJob) (id uint64, failure error) {
	c := e.searches
	release, err := c.pool.AcquireBulk(ctx, true)
	if err != nil {
		return 0, err
	}
	defer release()
	lease, err := c.measure(ctx, worker.BulkRole, 12<<20)
	if err != nil {
		return 0, err
	}
	defer c.release(lease)
	d, err := c.pool.OpenRootForRole(ctx, worker.BulkRole, c.path, []worker.ResourceKey{{Generation: job.plan.Store.Generation}})
	if d != nil {
		defer func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stop()
			failure = errors.Join(failure, d.Close(cleanup))
		}()
	}
	if err != nil {
		return 0, err
	}
	if job.copy {
		return 0, e.copyResults(ctx, d, job)
	}
	// Дополнительный OS lock удерживается Bulk даже при смерти родителя/зависшем
	// Mkdir до первой CP. Новый процесс не освобождает pins живого старого owner.
	rf, err := d.OpenObject(ctx, platform.ObjectName{Kind: platform.ExportObject, ID: 1, Generation: 1}, platform.ReadWrite)
	closeRegistry := true
	if rf != nil {
		defer func() {
			if closeRegistry {
				cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer stop()
				failure = errors.Join(failure, rf.Close(cleanup))
			}
		}()
	}
	if err != nil {
		return 0, err
	}
	if err = rf.LockSession(ctx); err != nil {
		return 0, err
	}
	registry, err := result.OpenExportRegistry(ctx, rf, d.SyncCache)
	if err != nil {
		return 0, err
	}
	plan := job.plan
	var definition *worker.Object
	var journalFile *worker.Object
	var selection *result.ExportSelectionReader
	if job.existing {
		id = plan.ExportID
		entry, err := registry.Entry(ctx, id)
		if err != nil {
			return id, err
		}
		if entry.Released {
			return id, nil
		}
		definition, err = exportObject(d, id, 1, false)
		if err != nil {
			return id, err
		}
		plan, err = readExportDefinition(ctx, definition)
		if err != nil {
			if job.discard {
				if releaseErr := registry.Release(ctx, id); releaseErr != nil {
					return id, releaseErr
				}
				return id, errExportAbandoned
			}
			return id, err
		}
		if plan.ExportID != id || plan.Store != entry.Store {
			return id, result.ErrExportRecovery
		}
		journalFile, err = exportObject(d, id, 3, true)
		if err != nil {
			return id, err
		}
	} else {
		pin, err := registry.Reserve(ctx, plan.Store)
		if err != nil {
			return 0, err
		}
		id = pin.ID
		plan.ExportID = id
		if len(job.selected) > 0 || job.rangeCount > 0 {
			file, err := createExportObject(ctx, d, platform.ObjectName{Kind: platform.ExportObject, ID: id, Generation: 2})
			if err != nil {
				return id, err
			}
			plan.Selection, err = result.CreateExportSelection(ctx, file, id, 2, plan.Store, plan.Boundary.Rows, func(emit func(uint64) error) error {
				return job.selection(ctx, emit)
			})
			if err != nil {
				return id, err
			}
		}
		definition, err = createExportObject(ctx, d, platform.ObjectName{Kind: platform.ExportObject, ID: id, Generation: 1})
		if err != nil {
			return id, err
		}
		if err = writeExportDefinition(ctx, definition, plan); err != nil {
			return id, err
		}
		journalFile, err = createExportObject(ctx, d, platform.ObjectName{Kind: platform.ExportObject, ID: id, Generation: 3})
		if err != nil {
			return id, err
		}
	}
	journal, err := result.OpenExportJournal(ctx, journalFile, d.SyncCache)
	if err != nil {
		if job.existing && job.discard {
			if releaseErr := registry.Release(ctx, id); releaseErr != nil {
				return id, releaseErr
			}
			return id, errExportAbandoned
		}
		return id, err
	}
	if job.existing && job.discard {
		if _, loadErr := journal.Load(ctx); loadErr != nil {
			if releaseErr := registry.Release(ctx, id); releaseErr != nil {
				return id, releaseErr
			}
			return id, errExportAbandoned
		}
	}
	if !plan.Selection.All {
		file, err := exportObject(d, id, 2, false)
		if err != nil {
			return id, err
		}
		selection, err = result.OpenExportSelection(ctx, file, plan.Selection, plan.Store, plan.Boundary.Rows)
		if err != nil {
			return id, err
		}
	}
	store, ledger, err := openExportStore(ctx, d, plan)
	if err != nil {
		return id, err
	}
	var expected *platform.ExportTargetEvidence
	publication := false
	if job.existing {
		data, err := journal.Load(ctx)
		if err != nil {
			return id, err
		}
		point, err := result.DecodeExportCheckpoint(data)
		if err != nil || point.Plan != plan {
			return id, errors.Join(result.ErrExportRecovery, err)
		}
		value := exportEvidence(point)
		expected = &value
		publication = point.Stage != "Prepared"
	}
	target, err := c.pool.OpenExportTarget(ctx, plan.Destination, id, expected, publication)
	if target != nil {
		defer func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stop()
			closeErr := target.Close(cleanup)
			if closeErr != nil {
				closeRegistry = false
			}
			failure = errors.Join(failure, closeErr)
		}()
	}
	if err != nil {
		return id, err
	}
	files, err := NewResultExportFiles(ctx, ResultExportConfig{Plan: plan, Registry: registry, Definition: definition, Journal: journal, Target: target, Store: store, Ledger: ledger, Selection: selection, Checkpointed: func(point result.ExportCheckpoint) {
		select {
		case e.progress <- DesktopEvent{Kind: "ExportCheckpoint", ResultSetID: point.Plan.ExportID, Bytes: point.ConfirmedOutputBytes}:
		default:
		}
	}})
	if err != nil {
		return id, err
	}
	var engine *result.Export
	if job.existing {
		engine, err = result.ResumeExport(ctx, store, files, plan, nil)
	} else {
		engine, err = result.StartExport(ctx, store, files, plan, nil)
	}
	if err != nil {
		return id, err
	}
	if job.discard {
		return id, engine.Discard(ctx)
	}
	return id, engine.Run(ctx, func(done, total uint64) error {
		_, err := c.call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte(fmt.Sprintf("Проверка сохранённого экспорта: %d из %d байт", done, total)))
		return err
	})
}

// sourceExportName читает immutable имя; current source после поиска не нужен.
func sourceExportName(ctx context.Context, l *result.Ledger, id uint64) (string, error) {
	s, err := l.ReadSource(ctx, id)
	if err != nil {
		return "", err
	}
	if s.DisplayName != "" {
		return s.DisplayName, nil
	}
	if s.Target.Path != "" {
		return s.Target.Path, nil
	}
	return fmt.Sprintf("Документ %d", s.Target.Version.DocumentID), nil
}

// measureResultsCopy выполняет проход измерения копирования результатов: считает
// длину вывода stream и проверяет его потоковым UTF8Validator. Payload результатов —
// байты проекции и может содержать недопустимые байты, а буфер обмена принимает
// только корректный UTF-8; поэтому такой вывод отклоняется с source.ErrInvalidEncoding
// до ClipboardBegin, и прежнее содержимое буфера обмена сохраняется.
func measureResultsCopy(stream func(func([]byte) error) error) (uint64, error) {
	var length uint64
	var validator source.UTF8Validator
	if err := stream(func(data []byte) error {
		if uint64(len(data)) > math.MaxInt64-length {
			return worker.ErrNoMemory
		}
		length += uint64(len(data))
		return validator.Feed(data, false)
	}); err != nil {
		return 0, err
	}
	return length, validator.Feed(nil, true)
}

// copyResults сначала считает точный вывод, допускает aggregate peak и только
// затем собирает native draft. При любом отказе старый clipboard сохраняется.
func (e *desktopExports) copyResults(ctx context.Context, d *worker.RemoteDirectory, job desktopExportJob) (failure error) {
	p := job.plan
	p.ExportID = 1
	p.Destination = filepath.Join(e.searches.path, "clipboard.txt")
	if len(job.selected) > 0 || job.rangeCount > 0 {
		h := sha256.New()
		var b [8]byte
		if err := job.selection(ctx, func(id uint64) error {
			binary.LittleEndian.PutUint64(b[:], id)
			_, _ = h.Write(b[:])
			return nil
		}); err != nil {
			return err
		}
		var digest [32]byte
		copy(digest[:], h.Sum(nil))
		p.Selection = result.ExportSelection{ID: 1, Generation: 1, Rows: job.selectionCount(), SHA256: digest}
	}
	s, l, err := openExportStore(ctx, d, p)
	if err != nil {
		return err
	}
	selected := func(ctx context.Context, ordinal uint64) (uint64, error) {
		if ordinal >= job.selectionCount() {
			return 0, result.ErrInvalid
		}
		if job.rangeCount > 0 {
			return job.rangeFirst + ordinal, ctx.Err()
		}
		return job.selected[ordinal], ctx.Err()
	}
	name := func(ctx context.Context, id uint64) (string, error) { return sourceExportName(ctx, l, id) }
	stream := func(emit func([]byte) error) error { return s.StreamExport(ctx, p, selected, name, emit) }
	length, err := measureResultsCopy(stream)
	if err != nil {
		return err
	}
	// Предел рабочего объёма копирование не отклоняет; проверка защищает только
	// от переполнения оценки.
	if length > (math.MaxInt64-(14<<20))/4 {
		return worker.ErrNoMemory
	}
	lease, err := e.searches.measure(ctx, worker.BulkRole, 4*length+(2<<20))
	if err != nil {
		return err
	}
	defer e.searches.release(lease)
	token := e.searches.operation.Add(1)
	call := func(kind uint32, offset uint64, data []byte) error {
		_, err := e.searches.call(ctx, qt.Request{Kind: kind, Arg0: offset, Arg1: token}, data)
		return err
	}
	if err = call(qt.ClipboardBeginCommand, length, nil); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer stop()
			_, err := e.searches.call(cleanup, qt.Request{Kind: qt.ClipboardAbortCommand, Arg1: token}, nil)
			failure = errors.Join(failure, err)
		}
	}()
	var offset uint64
	if err = stream(func(data []byte) error {
		if err := call(qt.ClipboardChunkCommand, offset, data); err != nil {
			return err
		}
		offset += uint64(len(data))
		return nil
	}); err != nil {
		return err
	}
	if err = call(qt.ClipboardCommitCommand, length, nil); err != nil {
		return err
	}
	done = true
	return nil
}

// initializeExports создаёт только private registry, пока State держит session lock.
func (o *desktopOwner) initializeExports(ctx context.Context) error {
	f, err := o.state.OpenObject(ctx, platform.ObjectName{Kind: platform.ExportObject, ID: 1, Generation: 1}, platform.OpenOrCreate)
	if f != nil {
		defer func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer stop()
			_ = f.Close(cleanup)
		}()
	}
	if err != nil {
		return err
	}
	if _, err = result.OpenExportRegistry(ctx, f, o.state.Sync); err != nil {
		return err
	}
	c, err := o.ensureSearches(ctx)
	if err != nil {
		return err
	}
	o.exports = newDesktopExports(c, o.exportResults, o.progress)
	o.exportsPtr.Store(o.exports)
	return o.offerExportRecovery(ctx)
}

// offerExportRecovery читает по одной ссылке/definition вне Bulk. Ответ «Позже»
// ничего не освобождает. Неизвестные схемы сохраняются для обследования.
func (o *desktopOwner) offerExportRecovery(ctx context.Context) error {
	f, err := o.state.Object(platform.ObjectName{Kind: platform.ExportObject, ID: 1, Generation: 1}, false)
	if err != nil {
		return err
	}
	r, err := result.OpenExportRegistry(ctx, f, o.state.Sync)
	if err != nil {
		return err
	}
	for ordinal := uint64(0); ordinal < r.Count(); ordinal++ {
		entry, err := r.Entry(ctx, ordinal+2)
		if err != nil {
			_, noticeErr := o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Повреждённые метаданные экспорта сохранены для обследования."))
			if noticeErr != nil {
				return noticeErr
			}
			continue
		}
		if entry.Released {
			continue
		}
		file, err := exportObject(o.state, entry.ID, 1, false)
		if err != nil {
			return err
		}
		plan, err := readExportDefinition(ctx, file)
		message := fmt.Sprintf("Незавершённый экспорт №%d\n%s\nПродолжить с проверкой сохранённого префикса или отбросить собственный временный вывод?", entry.ID, plan.Destination)
		unverified := err != nil
		if unverified {
			plan = result.ExportPlan{ExportID: entry.ID, Store: entry.Store}
			message = fmt.Sprintf("Подготовка экспорта №%d не подтверждена. Продолжение требует обследования. «Отбросить» снимет удержание результатов после завершения прежнего владельца; непроверенные временные файлы останутся для обследования.", entry.ID)
		}
		choice, _, err := o.prompt(ctx, nil, 10, message)
		if err != nil {
			return err
		}
		if choice == 0 {
			continue
		}
		if choice > 2 {
			return ErrInvalid
		}
		if unverified && choice == 1 {
			_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Продолжение неподтверждённой подготовки запрещено. Данные сохранены для обследования."))
			if err != nil {
				return err
			}
			continue
		}
		job := desktopExportJob{plan: plan, existing: true, discard: choice == 2}
		// Подтверждённый пользователем recovery не теряется при занятой очереди.
		for {
			err = o.exports.submit(ctx, job)
			if !errors.Is(err, worker.ErrBusy) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// resultExportAction фиксирует state под mutex, после чего панель можно закрывать.
func (o *desktopOwner) resultExportAction(ctx context.Context, request qt.ResultsRequest) error {
	if request.Action == qt.ResultsRecoverAction {
		return o.offerExportRecovery(ctx)
	}
	c := o.searches
	if c == nil || o.exports == nil {
		return document.ErrStale
	}
	c.mu.Lock()
	set := c.sets[request.ID]
	if set == nil || set.closing || set.generation != request.Generation || request.Sequence == 0 || request.Sequence > set.sequence || set.state.Schema == 0 {
		c.mu.Unlock()
		return document.ErrStale
	}
	state, status := set.state, set.status
	c.mu.Unlock()
	for _, row := range request.Selected {
		if row >= state.Boundary.Rows {
			return document.ErrStale
		}
	}
	if request.RangeCount > 0 && (request.First > state.Boundary.Rows || request.RangeCount > state.Boundary.Rows-request.First) {
		return document.ErrStale
	}
	plan := result.ExportPlan{Store: state.Identity, Boundary: state.Boundary, SourceLedger: state.Ledger, Completeness: status, Selection: result.ExportSelection{All: true, Rows: state.Boundary.Rows, SHA256: result.AllSelectionHash(state.Boundary.Rows)}, Format: "file-text-v1", Encoding: document.UTF8}
	job := desktopExportJob{plan: plan, selected: request.Selected, rangeFirst: request.First, rangeCount: request.RangeCount, copy: request.Action == qt.ResultsCopyAction || request.Action == qt.ResultsCopyRangeAction}
	if job.copy {
		return o.exports.submit(ctx, job)
	}
	return o.promptResultExport(ctx, job)
}

// promptResultExport выбирает назначение без перезаписи существующего файла.
func (o *desktopOwner) promptResultExport(ctx context.Context, job desktopExportJob) error {
	choice, path, err := o.prompt(ctx, nil, 1, "")
	if err != nil {
		return err
	}
	if choice == 0 {
		return nil
	}
	path, err = source.NormalizePath(o.options.BasePath, path)
	if err != nil {
		return err
	}
	job.plan.Destination = path
	return o.exports.submit(ctx, job)
}
