package app

import (
	"context"
	"errors"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// prompt не удерживает GUI поток и WAL coordinator. Result привязан к ACK ID;
// owned текст освобождается при любом исходе проверки correlation/binding.
func (o *desktopOwner) prompt(ctx context.Context, r *desktopRecord, kind uint64, text string) (uint64, string, error) {
	var uiDone <-chan struct{}
	if o.uiStop != nil {
		if o.uiStop.Err() != nil {
			return 0, "", context.Canceled
		}
		uiDone = o.uiStop.Done()
	}
	req := qt.Request{Kind: qt.DialogCommand, Arg0: kind}
	if r != nil {
		req = o.request(r, qt.DialogCommand)
		req.Arg0 = kind
	}
	ack, err := o.client.Call(ctx, req, []byte(text))
	if err != nil {
		return 0, "", err
	}
	select {
	case <-uiDone:
		return 0, "", context.Canceled
	case <-ctx.Done():
		return 0, "", ctx.Err()
	case event := <-o.prompts:
		var data []byte
		if event.Payload != 0 {
			data, err = qt.ReadPayload(event.Payload, 0, qt.MaxPayloadBytes)
			err = errors.Join(err, qt.FreePayload(event.Payload))
		}
		if err != nil {
			return 0, "", err
		}
		if event.RequestID != ack.RequestID || event.Arg0 != kind || event.View != req.View || event.DocumentID != req.DocumentID || event.Revision != req.ExpectedRevision || event.WindowGeneration != req.WindowGeneration || !utf8.Valid(data) {
			return 0, "", ErrInvalid
		}
		return event.Arg1, string(data), nil
	}
}

// saveDocument синхронизирует WAL до snapshot и обновляет привязку лишь после
// подтверждённой durable публикации. Неизвестные участники сохраняются для обследования.
func (o *desktopOwner) saveDocument(ctx context.Context, r *desktopRecord, saveAs bool) error {
	e := r.editor
	if e.Document.IsReadOnly() {
		return document.ErrReadOnly
	}
	if r.heldSave != nil || r.pendingSave.ID != 0 {
		return session.ErrGenerationUncertain
	}
	path := e.SourcePath
	if saveAs || path == "" {
		choice, picked, err := o.prompt(ctx, r, 1, path)
		if err != nil {
			return err
		}
		if choice == 0 {
			return context.Canceled
		}
		path, err = source.NormalizePath(o.options.BasePath, picked)
		if err != nil {
			return err
		}
		saveAs = true
	}
	options := platform.SaveOptions{Existing: !saveAs, Expected: e.Expected}
	if saveAs {
		options.Expected = source.SourceVersion{}
	}
	r.saveTarget = path
	r.saveAs = saveAs
	return o.saveAt(ctx, r, path, options, saveAs)
}

// saveAt сохраняет явно выбранное назначение; rebind отделён от Existing, потому
// что подтверждённый Save As может заменить уже существующий другой файл.
func (o *desktopOwner) saveAt(ctx context.Context, r *desktopRecord, path string, options platform.SaveOptions, rebind bool) error {
	e := r.editor
	if e.Document.IsReadOnly() {
		return document.ErrReadOnly
	}
	if r.heldSave != nil || r.pendingSave.ID != 0 {
		return session.ErrGenerationUncertain
	}
	if err := e.Log.Sync(ctx); err != nil {
		return err
	}
	snapshot, err := document.FreezeRoot(ctx, e.Document, e.Root, e.History, e.Generations)
	if err != nil {
		return err
	}
	heads, err := e.Generations.Capture()
	if err != nil {
		_ = snapshot.Close()
		return err
	}
	newSource := uint64(0)
	if rebind {
		newSource, err = o.index.AllocateID()
		if err != nil {
			_ = snapshot.Close()
			return err
		}
	}
	binding := session.SaveBinding{Document: e.Document.Snapshot(), Root: e.Root.Reference(), History: e.History.Reference(), Catalogue: e.Catalogue.Reference(), RecoveryGeneration: e.Generation, NewSourceID: newSource, Options: options}
	r.pendingSave = platform.ObjectName{Kind: platform.SaveObject, ID: o.operation, Generation: e.Generation}
	if err = o.checkpointRecord(ctx, r, false); err != nil {
		_ = snapshot.Close()
		return err
	}
	backend, err := o.state.BeginSave(ctx, path, r.pendingSave, binding)
	if backend == nil {
		_ = snapshot.Close()
		return err
	}
	r.heldSave = backend
	r.heldSnapshot = snapshot
	if err != nil {
		return err
	}
	result, saveErr := SaveFrozenRoot(ctx, o.operation, e.Document, snapshot, e.Resolver(), options, backend, newSource)
	if result.Outcome == SaveNeedsRecovery || result.Outcome == SaveDurabilityUncertain {
		return errors.Join(saveErr, session.ErrGenerationUncertain)
	}
	// До публикации ошибка не уничтожает root. Close с неизвестным результатом
	// удерживает capability и pin; повтор Save запрещён до обследования владельца.
	closeErr := backend.Close(ctx)
	if closeErr != nil {
		return errors.Join(saveErr, closeErr)
	}
	r.heldSave = nil
	r.heldSnapshot = nil
	r.pendingSave = platform.ObjectName{}
	err = errors.Join(saveErr, snapshot.Close())
	if result.Outcome != SaveSucceeded || !result.ModelUpdated {
		return errors.Join(err, o.checkpointRecord(ctx, r, false))
	}
	version, known := backend.PublishedVersion()
	if !known {
		return errors.Join(err, session.ErrGenerationUncertain)
	}
	e.SourcePath = path
	e.Expected = version
	r.externalSeen = nil
	e.savedRoot = e.Root.Reference()
	e.savedFormat = e.Document.Snapshot().Format
	mutation, mutErr := e.Generations.BeginMutation(heads)
	if mutErr == nil {
		next := heads.Heads()
		next.SavedRoot = e.savedRoot
		mutErr = mutation.Complete(next)
	}
	if mutErr != nil {
		return errors.Join(err, mutErr)
	}
	file := r.source.Source
	file.ID = e.Document.Snapshot().SourceID
	file.Path = path
	file.CanonicalPath = path
	file.Version = version
	if bindErr := o.index.RebindSource(e.Document.Snapshot().ID, file); bindErr != nil {
		return errors.Join(err, bindErr)
	}
	r.source.Source = file
	if err == nil {
		err = o.checkpointRecord(ctx, r, false)
	}
	return err
}

// closeDocument сохраняет/отбрасывает/отменяет именно выбранный документ.
func (o *desktopOwner) closeDocument(ctx context.Context, job desktopJob) (DesktopEvent, error) {
	r := o.records[document.DocumentID(job.document)]
	if r == nil {
		return DesktopEvent{}, document.ErrStale
	}
	if r.heldSave != nil || r.pendingSave.ID != 0 {
		return DesktopEvent{}, session.ErrGenerationUncertain
	}
	if r.editor != nil && r.editor.Document.Snapshot().Dirty {
		choice, _, err := o.prompt(ctx, r, 2, "Сохранить изменения перед закрытием?")
		if err != nil {
			return DesktopEvent{}, err
		}
		if choice == 0 {
			return DesktopEvent{Kind: "CloseCancelled", DocumentID: document.DocumentID(job.document)}, nil
		}
		if choice == 1 {
			if err = o.saveDocument(ctx, r, false); err != nil {
				return DesktopEvent{}, err
			}
		}
	}
	if r.filterPending != nil {
		releaseFilterMoves(r.filterPending.old.moves)
		r.filterPending = nil
	}
	if r.filter != nil {
		if err := o.resetFilter(ctx, r); err != nil {
			return DesktopEvent{}, err
		}
		// Сброс удаляет вид фильтра, из вкладки которого пришла команда, и
		// возвращает документу вид-оригинал; без этой замены closeTab сверял бы
		// запись с удалённым видом и отклонял закрытие как устаревшее.
		job.view, job.revision, job.generation = r.handle, r.revision, r.generation
	}
	if r.editor != nil {
		if err := o.checkpointRecord(ctx, r, true); err != nil {
			return DesktopEvent{}, err
		}
		if err := r.editor.Log.Sync(ctx); err != nil {
			return DesktopEvent{}, err
		}
		o.protection.remove(r.editor.Log)
		if o.styles != nil {
			o.styles.forget(uint64(r.editor.Document.Snapshot().ID))
		}
	} else if err := o.checkpointRecord(ctx, r, true); err != nil {
		return DesktopEvent{}, err
	}
	if r.source.Source.ID == 0 {
		if _, err := o.client.Call(ctx, o.request(r, qt.DisposeViewCommand), nil); err != nil {
			return DesktopEvent{}, err
		}
		r.releaseSearchQuery()
		delete(o.records, document.DocumentID(job.document))
		delete(o.wrapped, document.DocumentID(job.document))
		return DesktopEvent{Kind: "Closed", DocumentID: document.DocumentID(job.document)}, nil
	}
	return o.closeTab(ctx, job)
}

// closeAll не начинает drain до завершения всех решений пользователя.
func (o *desktopOwner) closeAll(ctx context.Context) (DesktopEvent, error) {
	// Решения собираются до удаления вкладок: Cancel второго диалога не закрывает
	// уже просмотренный первый документ. Сохранённые по явному выбору файлы остаются Saved.
	for _, r := range o.records {
		if r.heldSave != nil || r.pendingSave.ID != 0 {
			return DesktopEvent{}, session.ErrGenerationUncertain
		}
		if r.editor == nil {
			continue
		}
		if !r.pendingProjection {
			if err := o.capture(ctx, r, nil); err != nil {
				return DesktopEvent{}, err
			}
		}
		if !r.editor.Document.Snapshot().Dirty {
			continue
		}
		choice, _, err := o.prompt(ctx, r, 2, "Сохранить изменения перед выходом? При отмене все вкладки останутся открыты.")
		if err != nil {
			return DesktopEvent{}, err
		}
		if choice == 0 {
			for _, record := range o.records {
				record.discard = false
			}
			return DesktopEvent{Kind: "CloseCancelled"}, nil
		}
		if choice == 1 {
			if err = o.saveDocument(ctx, r, false); err != nil {
				return DesktopEvent{}, err
			}
		} else {
			r.discard = true
		}
	}
	return DesktopEvent{Kind: "Exit"}, nil
}

// errClipboardExported сообщает Cut, что экспорт не является заменой системного
// clipboard: успешный файл не разрешает удалять выделенный исходный текст.
var errClipboardExported = errors.New("выделение экспортировано без изменения clipboard")

// exportSelection пишет UTF-8 диапазон потоком через тот же протокол безопасной
// публикации. SaveRevision, SourceID и dirty исходного документа не меняются.
func (o *desktopOwner) exportSelection(ctx context.Context, r *desktopRecord) error {
	choice, _, err := o.prompt(ctx, r, 4, "Недостаточно памяти для полного буфера обмена. Экспортировать выделение в отдельный UTF-8 файл?")
	if err != nil {
		return err
	}
	if choice == 0 {
		return context.Canceled
	}
	choice, path, err := o.prompt(ctx, r, 1, "")
	if err != nil {
		return err
	}
	if choice == 0 {
		return context.Canceled
	}
	path, err = source.NormalizePath(o.options.BasePath, path)
	if err != nil {
		return err
	}
	stream, selected, err := o.selectionStream(r)
	if err != nil {
		return err
	}
	if !selected {
		return document.ErrInvalid
	}
	if err = o.stateDirectory(ctx); err != nil {
		return err
	}
	id, err := o.index.AllocateID()
	if err != nil {
		return err
	}
	if o.namespace == math.MaxUint64 {
		return document.ErrOverflow
	}
	o.namespace++
	doc, err := document.NewDocument(document.DocumentOptions{ID: document.DocumentID(id), RootID: document.RootID(id), Mode: document.Browse, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.NoRecovery})
	if err != nil {
		return err
	}
	// Отдельный root точно описывает экспортируемый диапазон. Поэтому save journal
	// не выдаёт частичный export за сохранённый полный root исходного документа.
	copyEditor, err := PrepareEditor(ctx, doc, nil, RemoteEditStorage{Directory: o.state, Pool: o.pool}, EditorOptions{Generation: o.namespace})
	if err != nil {
		return err
	}
	whole, err := copyEditor.WholeRange(ctx)
	if err != nil {
		return err
	}
	prepared, err := copyEditor.BeginEdit(ctx, doc.Snapshot().Revision, whole, o.operation)
	if err != nil {
		return err
	}
	if err = stream(ctx, func(data []byte) error { return prepared.appendExact(ctx, data) }); err != nil {
		_ = prepared.Abort()
		return err
	}
	if err = prepared.Commit(ctx); err != nil {
		return err
	}
	if err = copyEditor.Log.Sync(ctx); err != nil {
		return err
	}
	snapshot, err := document.FreezeRoot(ctx, doc, copyEditor.Root, copyEditor.History, copyEditor.Generations)
	if err != nil {
		return err
	}
	newSource, err := o.index.AllocateID()
	if err != nil {
		_ = snapshot.Close()
		return err
	}
	binding := session.SaveBinding{Document: doc.Snapshot(), Root: copyEditor.Root.Reference(), History: copyEditor.History.Reference(), Catalogue: copyEditor.Catalogue.Reference(), RecoveryGeneration: copyEditor.Generation, NewSourceID: newSource}
	backend, err := o.state.BeginSave(ctx, path, platform.ObjectName{Kind: platform.SaveObject, ID: o.operation, Generation: copyEditor.Generation}, binding)
	if backend == nil {
		_ = snapshot.Close()
		return err
	}
	r.heldSave = backend
	r.heldSnapshot = snapshot
	if err != nil {
		return err
	}
	result, err := SaveFrozenRoot(ctx, o.operation, doc, snapshot, copyEditor.Resolver(), platform.SaveOptions{}, backend, newSource)
	if result.Outcome == SaveNeedsRecovery || result.Outcome == SaveDurabilityUncertain {
		return errors.Join(err, session.ErrGenerationUncertain)
	}
	if closeErr := backend.Close(ctx); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	r.heldSave = nil
	r.heldSnapshot = nil
	if err = errors.Join(err, snapshot.Close()); err != nil {
		return err
	}
	return errClipboardExported
}

// reloadDocument получает явный отказ пользователя от dirty текста. Старый root
// остаётся зарегистрированным, пока новая версия не подготовлена; ошибка чтения
// возвращает прежнюю вкладку и индекс, а не уничтожает единственную копию правок.
func (o *desktopOwner) reloadDocument(ctx context.Context, r *desktopRecord) (event DesktopEvent, failure error) {
	if r.filter != nil {
		if err := o.resetFilter(ctx, r); err != nil {
			return event, err
		}
	}
	id := r.source.Document.Snapshot().ID
	if _, err := o.client.Call(ctx, o.request(r, qt.SetInputCommand), nil); err != nil {
		return event, err
	}
	defer func() {
		if failure != nil && ctx.Err() == nil && o.records[id] == r {
			failure = errors.Join(failure, o.tabState(ctx, r))
		}
	}()
	if err := o.index.Forget(id); err != nil {
		return DesktopEvent{}, err
	}
	format := r.source.Document.Snapshot().Format
	event, err := o.open(ctx, desktopJob{path: r.editor.SourcePath, format: &format, wrapOnOpen: o.wrapped[id]})
	if err != nil {
		if next := o.records[event.DocumentID]; next != nil && next != r {
			_, cleanupErr := o.closeDocument(ctx, desktopJob{document: uint64(event.DocumentID), view: next.handle, revision: next.revision, generation: next.generation})
			err = errors.Join(err, cleanupErr)
		}
		return event, errors.Join(err, o.index.RebindSource(id, r.source.Source))
	}
	if next := o.records[event.DocumentID]; next != nil {
		if next.language != r.language {
			if err = o.selectLanguage(ctx, next, uint64(r.language)); err != nil {
				return event, err
			}
		}
		req := o.request(next, qt.ShowViewCommand)
		req.Arg0 = uint64(r.handle)
		if _, err = o.client.Call(ctx, req, nil); err != nil {
			return event, err
		}
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.DisposeViewCommand), nil); err != nil {
		return event, err
	}
	o.protection.remove(r.editor.Log)
	r.releaseSearchQuery()
	delete(o.records, id)
	delete(o.wrapped, id)
	event.Kind = "Reloaded"
	return event, nil
}
