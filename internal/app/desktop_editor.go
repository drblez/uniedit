package app

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopEdit удерживает одну незавершённую native транзакцию и её причину отказа.
type desktopEdit struct {
	proposal         *PreparedEdit
	sequence, origin uint64
	failure          error
}

// stateDirectory открывает одну capability State; имена поколений создаются только no-clobber.
func (o *desktopOwner) stateDirectory(ctx context.Context) error {
	if o.state != nil {
		return nil
	}
	path := o.options.StatePath
	if path == "" {
		paths, err := platform.DefaultPaths(runtime.GOOS, os.Getenv("HOME"), os.Getenv("LOCALAPPDATA"), os.Getenv("XDG_STATE_HOME"), os.Getenv("XDG_CACHE_HOME"))
		if err != nil {
			return err
		}
		path = paths.State
	}
	o.options.StatePath = path
	d, err := o.pool.OpenStateRoot(ctx, path, []worker.ResourceKey{{Generation: 1}})
	o.state = d
	if err != nil {
		return err
	}
	// Время служит только кандидатом уникального имени. Ни восстановление, ни выбор
	// авторитетной версии не используют mtime или численный максимум этого имени.
	o.namespace = uint64(time.Now().UnixNano())
	o.registryFile, err = o.state.OpenObject(ctx, platform.ObjectName{Kind: platform.ManifestObject, ID: 1, Generation: 1}, platform.OpenOrCreate)
	if err != nil {
		return err
	}
	if err = o.registryFile.LockSession(ctx); err != nil {
		return err
	}
	o.restoreEntries = map[document.DocumentID]session.RegistryEntry{}
	o.registry, err = session.OpenRegistry(ctx, o.registryFile, func(entry session.RegistryEntry) error { o.restoreEntries[entry.DocumentID] = entry; return nil })
	if err != nil {
		return err
	}
	return o.state.Sync(ctx)
}

// prepareRecord публикует Edit только после автономной базы, WAL и manifest.
func (o *desktopOwner) prepareRecord(ctx context.Context, r *desktopRecord) (failure error) {
	if err := o.stateDirectory(ctx); err != nil {
		return err
	}
	if o.namespace == math.MaxUint64 {
		return document.ErrOverflow
	}
	o.namespace++
	var input *worker.RemoteFile
	var err error
	options := EditorOptions{Generation: o.namespace, ReadOnly: r.source.ReadOnlyRequested}
	if r.source.Source.ID != 0 {
		options.SourcePath = r.source.Source.Path
		options.Expected = r.source.Source.Version
		input, err = o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{VolumeID: options.Expected.Identity.VolumeID, Generation: 1, Known: true}})
		if input != nil {
			defer func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				failure = errors.Join(failure, input.Close(worker.WithOperationID(cleanup, o.operation)))
			}()
		}
		if err != nil {
			return err
		}
	}
	var base session.BaseInput
	if input != nil {
		base = input
	}
	o.preparing.Store(uint64(r.source.Document.Snapshot().ID))
	o.cancelPreparing.Store(false)
	defer o.preparing.Store(0)
	select {
	case o.progress <- DesktopEvent{Kind: "BrowseReady", DocumentID: r.source.Document.Snapshot().ID}:
	default:
	}
	lastProgress := time.Time{}
	options.Progress = func(progress session.BaseProgress) error {
		if o.cancelPreparing.Swap(false) {
			return context.Canceled
		}
		select {
		case job := <-o.browse:
			if err := o.browsePage(ctx, r, input, job); err != nil {
				return err
			}
		default:
		}
		if time.Since(lastProgress) >= 250*time.Millisecond {
			select {
			case o.progress <- DesktopEvent{Kind: "Preparing", DocumentID: r.source.Document.Snapshot().ID, Bytes: progress.Processed}:
			default:
			}
			lastProgress = time.Now()
		}
		return ctx.Err()
	}
	editor, err := PrepareEditor(ctx, r.source.Document, base, RemoteEditStorage{Directory: o.state, Pool: o.pool}, options)
	if err != nil {
		return err
	}
	r.editor = editor
	o.protection.add(editor.Log, editor.Document)
	o.active = editor.Document.Snapshot().ID
	if err = o.checkpointRecord(ctx, r, false); err != nil {
		return err
	}
	return o.installEditor(ctx, r)
}

// installEditor заменяет Browse готовой native проекцией авторитетного Editor.
func (o *desktopOwner) installEditor(ctx context.Context, r *desktopRecord) (failure error) {
	if r.hidden != nil {
		return worker.ErrResourceBlocked
	}
	previous := *r
	r.pendingProjection = true
	swapped, swapAttempted := false, false
	defer func() {
		if failure == nil || swapped {
			return
		}
		failed := *r
		if swapAttempted {
			// Потерянный ACK swap не даёт права уничтожить потенциально показанный вид.
			r.hidden = &previous
			return
		}
		var disposeErr error
		if r.handle != previous.handle {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_, disposeErr = o.client.Call(cleanup, o.request(r, qt.DisposeViewCommand), nil)
		}
		*r = previous
		r.pendingProjection = true
		if disposeErr != nil {
			failed.hidden = nil
			r.hidden = &failed
			failure = errors.Join(failure, disposeErr)
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		failure = errors.Join(failure, o.tabMetadata(cleanup, r))
	}()
	editor := r.editor
	old := r.handle
	state := editor.Document.Snapshot()
	request := qt.Request{Kind: qt.CreateEditorCommand, Flags: qt.WindowedProjection, DocumentID: uint64(state.ID), ExpectedRevision: uint64(state.Revision), WindowGeneration: r.generation + 1, Arg0: uint64(state.RootID), Arg1: uint64(old)}
	reply, err := o.client.Call(ctx, request, nil)
	if reply.View == 0 {
		return errors.Join(err, ErrInvalid)
	}
	// С этого момента handle нового скрытого вида имеет владельца и будет Dispose
	// даже при отмене ACK. Старое Browse ещё не удалено до полной проекции.
	r.handle = reply.View
	r.revision = uint64(state.Revision)
	r.generation = request.WindowGeneration
	r.root = state.RootID
	if err != nil {
		return err
	}
	if err = o.project(ctx, r); err != nil {
		return err
	}
	request = o.request(r, qt.SwapViewCommand)
	request.Arg0 = uint64(old)
	swapAttempted = true
	ack, err := o.client.Call(ctx, request, nil)
	if ack.RequestID != 0 && ack.Status == qt.OK {
		swapped = true
		r.pendingProjection = false
	}
	if err != nil {
		return err
	}
	swapped = true
	r.pendingProjection = false
	return o.tabState(ctx, r)
}

// tabState передаёт только метаданные и возможности, не содержимое документа.
func (o *desktopOwner) tabMetadata(ctx context.Context, r *desktopRecord) error {
	state := r.source.Document.Snapshot()
	title := filepath.Base(r.source.Source.Path)
	if r.editor != nil && r.editor.SourcePath != "" {
		title = filepath.Base(r.editor.SourcePath)
	}
	if title == "." || title == "" {
		title = "Без имени"
	}
	if r.pendingSave.ID != 0 {
		title += " [сохранение требует проверки]"
	}
	mode := state.Mode
	if r.pendingProjection {
		mode = document.Browse
		title += " [ожидание ресурсов]"
	}
	readonly := r.pendingProjection || r.editor == nil || state.Mode == document.Browse || r.source.Document.IsReadOnly()
	payload, err := (qt.TabState{Styling: r.styleStatus, Title: title, Format: state.Format, Mode: mode, Dirty: state.Dirty, ReadOnly: readonly}).Payload()
	if err != nil {
		return err
	}
	req := o.request(r, qt.SetTabStateCommand)
	for _, a := range []uint64{qt.CloseTabAction, qt.SelectAllAction, qt.CopyAction, qt.FindAction, qt.FindNextAction, qt.HighlightAction} {
		req.Arg0 |= 1 << a
	}
	if r.pendingProjection {
		req.Arg0 = 1 << qt.CloseTabAction
	}
	if !readonly {
		for _, a := range []uint64{qt.UndoAction, qt.RedoAction, qt.SaveAction, qt.SaveAsAction, qt.CutAction, qt.PasteAction, qt.ReplaceAction} {
			req.Arg0 |= 1 << a
		}
	}
	if _, err = o.client.Call(ctx, req, payload); err != nil {
		return err
	}
	return nil
}

// tabState обновляет метаданные и право нового ввода после завершённой проекции.
func (o *desktopOwner) tabState(ctx context.Context, r *desktopRecord) error {
	if err := o.tabMetadata(ctx, r); err != nil {
		return err
	}
	readonly := r.editor == nil || r.source.Document.IsReadOnly() || r.source.Document.Snapshot().Mode == document.Browse
	req := o.request(r, qt.SetInputCommand)
	if !readonly && !session.ObserveProtection(r.editor.Log.Snapshot(), time.Now()).BlockInput {
		req.Arg0 = 1
	}
	_, err := o.client.Call(ctx, req, nil)
	return err
}

// localRange переводит только координаты той проекции, которая действительно видна.
func (r *desktopRecord) localRange(ctx context.Context, start, end uint64) (document.DocRange, error) {
	if r.editor == nil {
		return document.DocRange{}, document.ErrReadOnly
	}
	if r.full {
		return r.editor.MapUTF8Range(ctx, start, end)
	}
	if r.page == nil {
		return document.DocRange{}, document.ErrStale
	}
	return r.page.Range(start, end, document.Revision(r.revision), r.generation)
}

// capture хранит логическое выделение, пока native serial не подтверждает новый ввод.
func (o *desktopOwner) capture(ctx context.Context, r *desktopRecord, s *qt.ViewSnapshot) error {
	if r.editor == nil {
		return nil
	}
	if s == nil {
		ack, err := o.client.Call(ctx, o.request(r, qt.CaptureViewCommand), nil)
		if ack.Payload != 0 {
			v, decodeErr := qt.DecodeViewSnapshot(ack)
			s = &v
			err = errors.Join(err, decodeErr)
		}
		if err != nil {
			return err
		}
		if s == nil {
			return ErrInvalid
		}
	}
	state := r.editor.View.Snapshot()
	if state.Selection.Active && s.Serial == r.serial {
		viewport, err := r.localRange(ctx, s.Viewport, s.Viewport)
		if err != nil {
			return err
		}
		state.Viewport = viewport.Start
		r.xOffset = s.XOffset
		return r.editor.View.Apply(state.Revision, state)
	}
	a, err := r.localRange(ctx, s.Anchor, s.Anchor)
	if err != nil {
		return err
	}
	b, err := r.localRange(ctx, s.Caret, s.Caret)
	if err != nil {
		return err
	}
	viewport, err := r.localRange(ctx, s.Viewport, s.Viewport)
	if err != nil {
		return err
	}
	state.Cursor = b.Start
	state.Viewport = viewport.Start
	state.Selection = view.Selection{}
	if s.Anchor != s.Caret {
		lo, hi := a.Start, b.Start
		if s.Anchor > s.Caret {
			lo, hi = hi, lo
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: lo, End: hi}}
	}
	r.serial = s.Serial
	r.xOffset = s.XOffset
	return r.editor.View.Apply(state.Revision, state)
}

// editFrame принимает не более одной proposal; данные записываются до возврата кредита.
func (o *desktopOwner) editFrame(ctx context.Context, job desktopJob) (DesktopEvent, error) {
	r := o.records[document.DocumentID(job.document)]
	if r != nil && r.pendingProjection {
		return DesktopEvent{Kind: "EditIgnored"}, nil
	}
	if r == nil || r.editor == nil || r.handle != job.view {
		return DesktopEvent{}, document.ErrStale
	}
	f := job.frame
	if job.revision != r.revision || job.generation != r.generation {
		return DesktopEvent{Kind: "EditIgnored", DocumentID: document.DocumentID(job.document)}, nil
	}
	if f.Event.Kind == qt.EditBeginEvent {
		if r.edit != nil || f.Event.Arg0 != r.seq+1 {
			return DesktopEvent{}, document.ErrSequence
		}
		r.seq = f.Event.Arg0
		span, err := r.localRange(ctx, f.Start, f.End)
		logical := r.editor.View.Snapshot()
		if logical.Selection.Active && r.serial == f.Event.RequestID {
			span = logical.Selection.Range
			err = nil
		}
		edit := &desktopEdit{sequence: f.Event.Arg0, origin: f.Event.Arg1, failure: err}
		r.edit = edit
		if err == nil {
			edit.proposal, edit.failure = r.editor.BeginEdit(ctx, document.Revision(job.revision), span, f.GroupID)
		}
		return DesktopEvent{Kind: "EditPending", DocumentID: logical.DocumentID}, nil
	}
	edit := r.edit
	if edit == nil || edit.sequence != f.Event.Arg0 {
		return DesktopEvent{}, document.ErrSequence
	}
	if f.Event.Kind == qt.EditDataEvent {
		if edit.failure == nil {
			if edit.proposal.Received() != f.Event.Arg1 {
				edit.failure = document.ErrSequence
			} else {
				edit.failure = edit.proposal.Append(ctx, f.Data)
			}
		}
		if edit.origin != uint64(document.KeyboardEdit) {
			req := o.request(r, qt.EditDataDoneCommand)
			req.Arg0 = edit.sequence
			req.Arg1 = f.Event.Arg1 + uint64(len(f.Data))
			if _, err := o.client.Call(ctx, req, nil); err != nil {
				return DesktopEvent{}, err
			}
		}
		return DesktopEvent{Kind: "EditData", DocumentID: document.DocumentID(job.document), Bytes: uint64(len(f.Data))}, nil
	}
	if f.Event.Status != qt.OK {
		edit.failure = errors.Join(edit.failure, &qt.Error{Status: f.Event.Status})
	}
	if edit.failure == nil && edit.proposal.Received() != f.Event.Arg1 {
		edit.failure = document.ErrSequence
	}
	before := r.editor.Document.Snapshot()
	if edit.failure == nil {
		edit.failure = edit.proposal.Commit(ctx)
	} else if edit.proposal != nil {
		edit.failure = errors.Join(edit.failure, edit.proposal.Abort())
	}
	r.edit = nil
	after := r.editor.Document.Snapshot()
	// Даже ошибка логического viewport после durable Commit не означает откат root.
	committed := after.Revision > before.Revision
	keepFull := r.full
	if keepFull && edit.failure == nil && committed {
		measurement, err := o.reserve(ctx, false)
		if err != nil {
			return DesktopEvent{}, err
		}
		measurement.Release()
		upper, err := r.editor.storedUpperUTF8()
		if err != nil {
			return DesktopEvent{}, err
		}
		estimate, err := projectionPeak(upper, r.editor.Root.Stats().LineBreaks, false)
		if err != nil {
			return DesktopEvent{}, err
		}
		lease, err := o.governor.Reserve(ctx, worker.ViewportRole, worker.Editing, estimate, time.Now())
		if err == nil {
			lease.Release()
		} else if errors.Is(err, worker.ErrNoMemory) {
			keepFull = false
		} else {
			return DesktopEvent{}, err
		}
	}
	if edit.failure == nil && committed && keepFull && edit.origin == uint64(document.KeyboardEdit) {
		size, err := r.editor.UTF8Length(ctx)
		if err != nil {
			return DesktopEvent{}, err
		}
		req := o.request(r, qt.AcceptEditCommand)
		req.ExpectedRevision = uint64(after.Revision)
		req.WindowGeneration++
		req.Arg0 = edit.sequence
		req.Arg1 = uint64(after.RootID)
		var data [8]byte
		binary.LittleEndian.PutUint64(data[:], size)
		if _, err = o.client.Call(ctx, req, data[:]); err != nil {
			return DesktopEvent{}, err
		}
		r.revision = req.ExpectedRevision
		r.generation = req.WindowGeneration
		r.root = after.RootID
	} else {
		req := o.request(r, qt.ResolveEditCommand)
		req.Arg0 = edit.sequence
		req.Arg1 = 2
		if committed {
			req.Arg1 = 1
		}
		if _, err := o.client.Call(ctx, req, nil); err != nil {
			return DesktopEvent{}, errors.Join(edit.failure, err)
		}
		if err := o.project(ctx, r); err != nil {
			return DesktopEvent{}, errors.Join(edit.failure, err)
		}
	}
	if err := o.tabState(ctx, r); err != nil {
		return DesktopEvent{}, errors.Join(edit.failure, err)
	}
	o.tryStyling(ctx, r, false)
	after = r.editor.Document.Snapshot()
	return DesktopEvent{Kind: "Edited", DocumentID: after.ID, Mode: after.Mode}, edit.failure
}

// action выполняет действия целого root, а native служит только проекцией.
func (o *desktopOwner) action(ctx context.Context, job desktopJob) (DesktopEvent, error) {
	if job.action == desktopStyleStatus {
		styled := job.style
		r := o.records[document.DocumentID(styled.binding.DocumentID)]
		if r == nil {
			return DesktopEvent{Kind: "StyleStatus"}, nil
		}
		if styled.kind == "StyleDisabled" {
			r.styleStatus = styled.status
		} else if (styled.kind == "Styled" || styled.kind == "StyledCached") && r.revision == styled.binding.ExpectedRevision && r.generation == styled.binding.WindowGeneration {
			r.styleStatus = qt.StyleReady
		} else {
			return DesktopEvent{Kind: "StyleStatus"}, nil
		}
		return DesktopEvent{Kind: "StyleStatus"}, o.tabMetadata(ctx, r)
	}
	if job.action == desktopReproject {
		o.governor.SetMaxAllocation(job.arg)
		r := o.records[o.active]
		if r == nil || r.editor == nil {
			return DesktopEvent{Kind: "Projection"}, nil
		}
		if r.pendingProjection {
			err := o.installEditor(ctx, r)
			return DesktopEvent{Kind: "Projection", DocumentID: r.editor.Document.Snapshot().ID, Mode: r.editor.Document.Snapshot().Mode}, err
		}
		if err := o.capture(ctx, r, nil); err != nil {
			return DesktopEvent{}, err
		}
		if err := o.project(ctx, r); err != nil {
			return DesktopEvent{}, err
		}
		if err := o.tabState(ctx, r); err != nil {
			return DesktopEvent{}, err
		}
		return DesktopEvent{Kind: "Projection", DocumentID: r.editor.Document.Snapshot().ID, Mode: r.editor.Document.Snapshot().Mode}, nil
	}
	if job.action == desktopInitialize {
		return o.initializeSession(ctx)
	}
	if job.action == qt.OpenEncodingAction {
		choice, _, err := o.prompt(ctx, nil, 5, "Выберите кодировку открываемых файлов")
		if err != nil {
			return DesktopEvent{}, err
		}
		if choice == 0 {
			return DesktopEvent{Kind: "Cancelled"}, nil
		}
		formats := []document.Format{{Encoding: document.UTF8, InsertionEOL: document.LF}, {Encoding: document.UTF8, BOM: true, InsertionEOL: document.LF}, {Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}, {Encoding: document.UTF16BE, BOM: true, InsertionEOL: document.LF}, {Encoding: document.CP1251, InsertionEOL: document.LF}, {Encoding: document.CP1252, InsertionEOL: document.LF}, {Encoding: document.KOI8R, InsertionEOL: document.LF}, {Encoding: document.CP866, InsertionEOL: document.LF}}
		if choice > uint64(len(formats)) {
			return DesktopEvent{}, ErrInvalid
		}
		return DesktopEvent{Kind: "OpenEncoding", Format: formats[choice-1]}, nil
	}
	if job.action == qt.NewAction {
		return o.newDocument(ctx)
	}
	if job.action == qt.CloseAction {
		return o.closeAll(ctx)
	}
	if job.action == qt.CancelAction && job.document == 0 {
		job.document = uint64(o.active)
		if active := o.records[o.active]; active != nil {
			job.view = active.handle
		} else {
			return DesktopEvent{Kind: "Cancelled"}, nil
		}
	}
	r := o.records[document.DocumentID(job.document)]
	if r == nil || r.handle != job.view {
		return DesktopEvent{}, document.ErrStale
	}
	if job.action == qt.CancelAction {
		if r.editor == nil || r.pendingProjection {
			return DesktopEvent{Kind: "Cancelled"}, nil
		}
		sequence := r.seq + 1
		if r.edit != nil {
			sequence = r.edit.sequence
			if r.edit.proposal != nil {
				if err := r.edit.proposal.Abort(); err != nil {
					return DesktopEvent{}, err
				}
			}
			r.edit = nil
		}
		req := o.request(r, qt.ResolveEditCommand)
		req.Arg0, req.Arg1 = sequence, 2
		if _, err := o.client.Call(ctx, req, nil); err != nil {
			var status *qt.Error
			if errors.As(err, &status) && status.Status == qt.StaleRevision {
				return DesktopEvent{Kind: "Cancelled"}, nil
			}
			return DesktopEvent{}, err
		}
		r.seq = sequence
		if err := o.project(ctx, r); err != nil {
			return DesktopEvent{}, err
		}
		return DesktopEvent{Kind: "Cancelled", DocumentID: r.editor.Document.Snapshot().ID}, o.tabState(ctx, r)
	}
	// Save не использует локальный диапазон: intent относится к актуальному root
	// после завершения ранее принятой native proposal.
	if job.action != qt.SaveAction && job.action != qt.SaveAsAction && (job.revision != r.revision || job.generation != r.generation) {
		return DesktopEvent{}, document.ErrStale
	}
	if job.action == qt.CloseTabAction {
		return o.closeDocument(ctx, job)
	}
	if r.editor == nil || r.pendingProjection {
		if job.action == qt.NextPageAction || job.action == qt.PreviousPageAction {
			file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
			if file != nil {
				defer file.Close(ctx)
			}
			if err != nil {
				return DesktopEvent{}, err
			}
			err = o.browsePage(ctx, r, file, job)
			return DesktopEvent{Kind: "Browsed", DocumentID: r.source.Document.Snapshot().ID}, err
		}
		return DesktopEvent{}, document.ErrReadOnly
	}
	o.active = r.editor.Document.Snapshot().ID
	if job.action == qt.NavigateAction && r.editor.View.Snapshot().Selection.Active && job.snapshot != nil && job.snapshot.Serial <= r.serial+1 {
		r.serial = job.snapshot.Serial
		job.snapshot = nil
	} else if job.action != qt.SaveAction && job.action != qt.SaveAsAction {
		if err := o.capture(ctx, r, job.snapshot); err != nil {
			return DesktopEvent{}, err
		}
	}
	var err error
	switch job.action {
	case qt.SelectAllAction:
		_, err = r.editor.SelectAll(ctx)
		if err == nil {
			err = o.restoreSelection(ctx, r)
		}
	case qt.CopyAction, qt.CutAction:
		err = o.copySelection(ctx, r)
		if errors.Is(err, worker.ErrNoMemory) {
			err = o.exportSelection(ctx, r)
		}
		if errors.Is(err, errClipboardExported) {
			err = nil
			break
		}
		if err == nil && job.action == qt.CutAction {
			state := r.editor.View.Snapshot()
			if state.Selection.Active {
				err = r.editor.Replace(ctx, state.Revision, state.Selection.Range, o.operation, nil)
				if err == nil {
					err = o.project(ctx, r)
				}
			}
		}
	case qt.PasteAction:
		_, err = o.client.Call(ctx, o.request(r, qt.PasteCommand), nil)
	case qt.UndoAction, qt.RedoAction:
		err = r.editor.StepHistory(ctx, r.editor.Document.Snapshot().Revision, job.action == qt.RedoAction)
		if err == nil {
			err = o.project(ctx, r)
		}
	case qt.SaveAction, qt.SaveAsAction:
		err = o.saveDocument(ctx, r, job.action == qt.SaveAsAction)
		for errors.Is(err, ErrSaveConflict) {
			choice, _, promptErr := o.prompt(ctx, r, 3, "Файл назначения изменился. Правки сохранены в буфере. Выберите дальнейшее действие.")
			if promptErr != nil {
				return DesktopEvent{}, promptErr
			}
			if choice == 0 {
				err = context.Canceled
				break
			}
			if choice == 2 {
				return o.reloadDocument(ctx, r)
			}
			var next context.Context
			next, err = o.nextContext(ctx)
			if err != nil {
				break
			}
			if choice == 1 {
				err = o.saveDocument(next, r, true)
			} else if choice == 3 {
				version, readErr := o.currentVersion(next, r.saveTarget)
				if readErr != nil {
					err = readErr
					break
				}
				err = o.saveAt(next, r, r.saveTarget, platform.SaveOptions{Existing: true, Expected: version}, r.saveAs)
			} else {
				err = ErrInvalid
			}
		}
	case qt.HighlightAction:
		o.tryStyling(ctx, r, true)
	case qt.NavigateAction, qt.NextPageAction, qt.PreviousPageAction:
		beforeMode := r.editor.Document.Snapshot().Mode
		err = o.navigate(ctx, r, job)
		after := r.editor.Document.Snapshot()
		if err == nil && beforeMode != after.Mode {
			err = o.tabMetadata(ctx, r)
		}
		// Навигация не меняет dirty/capabilities. Finish уже атомарно вернул
		// разрешение ввода после допуска нового окна.
		return DesktopEvent{Kind: "Action", DocumentID: after.ID, Mode: after.Mode}, err
	case qt.FindAction, qt.FindNextAction, qt.ReplaceAction:
		err = o.findAction(ctx, r, job.action)
	default:
		err = ErrInvalid
	}
	if err == nil && job.action != qt.PasteAction {
		err = o.tabState(ctx, r)
	}
	if err == nil && (job.action == qt.SaveAction || job.action == qt.SaveAsAction) {
		o.tryStyling(ctx, r, false)
	}
	state := r.source.Document.Snapshot()
	return DesktopEvent{Kind: "Action", DocumentID: state.ID, Mode: state.Mode}, err
}

// copySelection допускает полный clipboard только после оценки UTF-16 draft и его peak.
func (o *desktopOwner) copySelection(ctx context.Context, r *desktopRecord) (failure error) {
	state := r.editor.View.Snapshot()
	if !state.Selection.Active {
		return nil
	}
	span := state.Selection.Range
	var length uint64
	if err := r.editor.StreamUTF8(ctx, span, func(data []byte) error {
		var err error
		length, err = document.Add64(length, uint64(len(data)))
		return err
	}); err != nil {
		return err
	}
	if length > math.MaxInt64/4 {
		return worker.ErrNoMemory
	}
	measurement, err := o.reserve(ctx, false)
	if err != nil {
		return err
	}
	measurement.Release()
	lease, err := o.governor.Reserve(ctx, worker.ViewportRole, worker.Editing, worker.PeakEstimate{Known: true, NativeText: 4 * length, GoBuffers: 1 << 20, Queues: 1 << 20}, time.Now())
	if err != nil {
		return err
	}
	defer lease.Release()
	req := o.request(r, qt.ClipboardBeginCommand)
	req.Arg0 = length
	req.Arg1 = o.operation
	if _, err = o.client.Call(ctx, req, nil); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			abort := o.request(r, qt.ClipboardAbortCommand)
			abort.Arg1 = o.operation
			_, e := o.client.Call(cleanup, abort, nil)
			failure = errors.Join(failure, e)
		}
	}()
	var offset uint64
	if err = r.editor.StreamUTF8(ctx, span, func(data []byte) error {
		req := o.request(r, qt.ClipboardChunkCommand)
		req.Arg0 = offset
		req.Arg1 = o.operation
		_, err := o.client.Call(ctx, req, data)
		if err == nil {
			offset += uint64(len(data))
		}
		return err
	}); err != nil {
		return err
	}
	req = o.request(r, qt.ClipboardCommitCommand)
	req.Arg0 = length
	req.Arg1 = o.operation
	_, err = o.client.Call(ctx, req, nil)
	done = err == nil
	return err
}

// newDocument готовит пустую защищённую модель, а не временный файл пользователя.
func (o *desktopOwner) newDocument(ctx context.Context) (DesktopEvent, error) {
	lease, err := o.reserve(ctx, true)
	if err != nil {
		return DesktopEvent{}, err
	}
	defer lease.Release()
	id, err := o.index.AllocateID()
	if err != nil {
		return DesktopEvent{}, err
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: document.DocumentID(id), RootID: document.RootID(id), Mode: document.Browse, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.NoRecovery})
	if err != nil {
		return DesktopEvent{}, err
	}
	// Создаём пустой Browse для единого атомарного пути публикации нового вида.
	ack, err := o.client.Call(ctx, qt.Request{Kind: qt.CreateBrowseCommand, DocumentID: id, ExpectedRevision: 1, WindowGeneration: 1, Arg0: id}, nil)
	if ack.View == 0 {
		return DesktopEvent{}, errors.Join(err, ErrInvalid)
	}
	r := &desktopRecord{source: &OpenedSource{Document: doc}, handle: ack.View, generation: 1, revision: 1, root: document.RootID(id)}
	o.records[document.DocumentID(id)] = r
	if err != nil {
		return DesktopEvent{}, err
	}
	if err = o.prepareRecord(ctx, r); err != nil {
		return DesktopEvent{}, err
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil); err != nil {
		return DesktopEvent{}, err
	}
	return DesktopEvent{Kind: "Opened", DocumentID: document.DocumentID(id), Mode: doc.Snapshot().Mode}, nil
}

// pageLocal находит локальный UTF-8 offset логической границы без полного индекса.
func pageLocal(page *view.ViewportPage, p document.DocPosition) (uint64, bool) {
	if page.WindowMap.Length == 0 {
		return 0, p == page.WindowMap.EmptyAnchor
	}
	var local uint64
	for _, f := range page.Fragments {
		raw := f.Range.Start.Offset
		for offset := 0; offset < len(f.Text); {
			if p.PieceID == f.Range.Start.PieceID && p.Offset == raw {
				return local + uint64(offset), true
			}
			ch, n := utf8.DecodeRune(f.Text[offset:])
			size, err := source.EncodedRuneBytes(f.Encoding, ch)
			if err != nil {
				return 0, false
			}
			raw += size
			offset += n
		}
		local += uint64(len(f.Text))
		if p == f.Range.End {
			return local, true
		}
	}
	return 0, false
}
