package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// externalChangeDialog предлагает отдельную копию/перечитывание, без overwrite исходника.
const externalChangeDialog uint64 = 12

// externalObservation связывает подтверждение с конкретным путём и metadata;
// отсутствие файла — самостоятельное состояние, не нулевая версия существующего.
type externalObservation struct {
	path     string
	metadata source.Metadata
	missing  bool
}

// externalTick проверяет активный Edit и одну фоновую вкладку по кругу.
// Metadata получает worker; текст/полный hash не сканируются и GUI не блокируется.
func (o *desktopOwner) externalTick(ctx context.Context) error {
	if r := o.records[o.active]; r != nil {
		if err := o.checkExternal(ctx, r); err != nil {
			return err
		}
	}
	var candidate, first document.DocumentID
	for id, r := range o.records {
		if id == o.active || r.editor == nil || r.editor.SourcePath == "" {
			continue
		}
		if first == 0 || id < first {
			first = id
		}
		if id > o.externalCursor && (candidate == 0 || id < candidate) {
			candidate = id
		}
	}
	if candidate == 0 {
		candidate = first
	}
	if candidate == 0 {
		return nil
	}
	o.externalCursor = candidate
	return o.checkExternal(ctx, o.records[candidate])
}

// checkExternal открывает одно окно до разрешения внешнего конфликта. Pending edit
// сначала должен завершиться: SetInput/Capture возвращают Busy и откладывают тик.
func (o *desktopOwner) checkExternal(ctx context.Context, r *desktopRecord) (failure error) {
	if r == nil || r.editor == nil || r.pendingProjection || r.editor.SourcePath == "" || r.heldSave != nil || r.pendingSave.ID != 0 {
		return nil
	}
	// Cancel поиска может завершить общий readonly Viewport owner. Снимок ctx
	// остаётся валиден и после снятия active: не принимаем старый ответ за
	// ошибку исходного файла, а повторяем проверку следующим периодическим тиком.
	var searchRun context.Context
	if searches := o.searchesPtr.Load(); searches != nil {
		searches.mu.Lock()
		if searches.active != nil {
			searchRun = searches.active.runCtx
		}
		searches.mu.Unlock()
	}
	if searchRun != nil && searchRun.Err() != nil {
		return nil
	}
	inspector := worker.RemoteInspector{Pool: o.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}
	metadata, err := inspector.Inspect(ctx, r.editor.SourcePath)
	if searchRun != nil && searchRun.Err() != nil &&
		(errors.Is(err, worker.ErrQueueClosed) || errors.Is(err, worker.ErrResourceBlocked)) {
		return nil
	}
	observation := externalObservation{path: r.editor.SourcePath, metadata: metadata}
	if err != nil {
		var remote *worker.RemoteError
		if !errors.As(err, &remote) || remote.Code != "NotFound" {
			return err
		}
		observation.missing = true
	}
	expected := r.source.Source
	expected.Version = r.editor.Expected
	if !observation.missing && observedSource(expected, metadata) {
		r.externalSeen = nil
		return nil
	}
	// После «Отмена» конфликт остаётся видимым в заголовке. Новые append того
	// же файла не требуют отвечать каждые 250 мс; Save всё равно проверит Expected.
	if r.externalSeen != nil && r.externalSeen.path == observation.path {
		return nil
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.SetInputCommand), nil); err != nil {
		var native *qt.Error
		if errors.As(err, &native) && native.Status == qt.Busy {
			return nil
		}
		return err
	}
	id := r.source.Document.Snapshot().ID
	defer func() {
		if ctx.Err() == nil && o.records[id] == r {
			failure = errors.Join(failure, o.tabState(ctx, r))
		}
	}()
	if err = o.capture(ctx, r, nil); err != nil {
		return err
	}
	r.externalSeen = &observation
	if _, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil); err != nil {
		return err
	}
	o.active = id
	select {
	case o.progress <- DesktopEvent{Kind: "ExternalChanged", DocumentID: id, Revision: r.editor.Document.Snapshot().Revision}:
	default:
	}
	event, err := o.resolveExternal(ctx, r)
	if err != nil {
		return err
	}
	select {
	case o.progress <- event:
	default:
	}
	return nil
}

// resolveExternal сохраняет root до подтверждённого Save As либо подготовки
// перечитанной версии. Cancel подтверждает только уведомление, не потерю правок.
func (o *desktopOwner) resolveExternal(ctx context.Context, r *desktopRecord) (DesktopEvent, error) {
	event := DesktopEvent{Kind: "ExternalChangeResolved", DocumentID: r.source.Document.Snapshot().ID}
	for {
		choice, _, err := o.prompt(ctx, r, externalChangeDialog, "Файл изменён другим процессом. Текст и Undo сохранены в этой вкладке. Перечитайте файл или сохраните текущий текст под другим именем.")
		if err != nil {
			return event, err
		}
		switch choice {
		case 0:
			return event, nil
		case 1:
			// Каждая попытка получает собственное имя save journal; после отказа
			// no-clobber старое имя нельзя использовать для другого назначения.
			next, e := o.nextContext(ctx)
			if e != nil {
				return event, e
			}
			err = o.saveDocument(next, r, true)
			if errors.Is(err, ErrSaveConflict) {
				continue
			}
			if errors.Is(err, context.Canceled) {
				return event, nil
			}
			if err == nil {
				event.Kind = "SavedAs"
			}
			return event, err
		case 2:
			if r.editor.Document.Snapshot().Dirty {
				confirm, _, err := o.prompt(ctx, r, 9, "Перечитать файл и отбросить несохранённые изменения этой вкладки?")
				if err != nil {
					return event, err
				}
				if confirm != 1 {
					return event, nil
				}
			}
			return o.reloadDocument(ctx, r)
		default:
			return event, ErrInvalid
		}
	}
}
