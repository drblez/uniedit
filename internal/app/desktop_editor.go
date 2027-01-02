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

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/scripting"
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
	// widened отмечает диапазон, расширенный до целых недопустимых единиц: native
	// показывает иной результат, и проекция перестраивается из root.
	widened bool
	// provisional отличает показанный ввод от потокового producer того же origin.
	provisional bool
	// nativeText/nativeStart/nativeEnd сохраняют bounded delta для карты Windowed.
	nativeText             []byte
	nativeStart, nativeEnd uint64
	// retained копирует принятый ввод документа не в UTF-8 до maxRetainedInput,
	// чтобы повторить его после перехода на UTF-8; dropped — ввод больше предела.
	retained []byte
	dropped  bool
}

// maxRetainedInput ограничивает копию ввода для повтора после перехода на UTF-8.
const maxRetainedInput = 64 << 20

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
	o.restoreOrder = map[document.DocumentID]uint64{}
	var order uint64
	o.registry, err = session.OpenRegistry(ctx, o.registryFile, func(entry session.RegistryEntry) error {
		order++
		o.restoreEntries[entry.DocumentID] = entry
		o.restoreOrder[entry.DocumentID] = order
		return nil
	})
	if err != nil {
		return err
	}
	if err = o.loadProfile(ctx); err != nil {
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
				cleanup, cancel := worker.Detached(ctx)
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
			var err error
			if job.action == qt.SelectPositionAction {
				err = o.selectBrowse(ctx, r, job)
			} else {
				err = o.browsePage(ctx, r, input, job)
			}
			if err != nil && !errors.Is(err, document.ErrStale) {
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
	if err = adoptBrowseView(ctx, r, editor); err != nil {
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
			cleanup, cancel := worker.Detached(ctx)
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
		cleanup, cancel := worker.Detached(ctx)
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
	// Масштаб задаётся до раскладки: иначе default font успевал ограничить
	// нижний viewport числом строк другого размера и позиция терялась.
	zoomRequest := o.request(r, qt.ZoomCommand)
	zoomRequest.Arg0 = uint64(int64(r.zoom) + 100)
	if _, err = o.client.Call(ctx, zoomRequest, nil); err != nil {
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
	if r.externalSeen != nil {
		title += " [изменён на диске]"
	}
	if r.pendingSave.ID != 0 {
		title += " [сохранение требует проверки]"
	}
	if r.filterPending != nil {
		title += " [фильтр устарел; полный документ]"
	}
	if r.filter != nil {
		if r.filter.visible.Stats().Visible == 0 {
			title += " [нет видимых строк]"
		} else {
			title += " [фильтр]"
		}
	}
	mode := state.Mode
	if r.pendingProjection {
		mode = document.Browse
		title += " [ожидание ресурсов]"
	}
	readonly := r.pendingProjection || r.editor == nil || state.Mode == document.Browse || r.source.Document.IsReadOnly()
	line, column := r.browseCoordinates()
	payload, err := (qt.TabState{Styling: r.styleStatus, Language: r.language, Title: title, Format: state.Format, Mode: mode, Dirty: state.Dirty, ReadOnly: readonly, Line: line, Column: column}).Payload()
	if err != nil {
		return err
	}
	req := o.request(r, qt.SetTabStateCommand)
	for _, a := range []uint64{qt.RunScriptAction, qt.WrapAction, qt.JSONTreeAction, qt.XMLTreeAction, qt.StructureCursorAction, qt.XPathAction, qt.XMLValidateAction, qt.XMLTextAction, qt.XMLAttributesAction, qt.XMLFoldAction, qt.FoldBlockAction, qt.UnfoldAllAction, qt.JSONValidateAction, qt.JSONLValidateAction, qt.JSONKeysAction, qt.JSONValuesAction, qt.OnlyAction, qt.ContextAction, qt.ExcludeAction, qt.ResetFilterAction, qt.CloseTabAction, qt.SelectAllAction, qt.CopyAction, qt.FindAction, qt.FindNextAction, qt.HighlightAction, qt.LanguageAction, qt.GoToLineAction} {
		req.Arg0 |= 1 << a
	}
	if r.editor == nil && r.filter == nil {
		req.Arg0 |= 1<<qt.FollowAction | 1<<qt.AutoScrollAction | 1<<qt.PrepareEditAction | 1<<qt.BuildIndexAction
	}
	if r.editor == nil {
		req.Arg0 |= 1 << qt.PrepareEditAction
	}
	if r.pendingProjection {
		req.Arg0 = 1<<qt.WrapAction | 1<<qt.CloseTabAction | 1<<qt.FindAction | 1<<qt.FindNextAction | 1<<qt.GoToLineAction
	}
	if !readonly {
		for _, a := range []uint64{qt.Base64EncodeAction, qt.Base64DecodeAction, qt.Base64URLEncodeAction, qt.Base64URLDecodeAction, qt.XMLFormatAction, qt.JSONFormatAction, qt.JSONLFormatAction, qt.UndoAction, qt.RedoAction, qt.SaveAction, qt.SaveAsAction, qt.CutAction, qt.PasteAction, qt.ReplaceAction} {
			req.Arg0 |= 1 << a
		}
	}
	if _, err = o.client.Call(ctx, req, payload); err != nil {
		return err
	}
	if err = o.navigationMetadata(ctx, r); err != nil {
		return err
	}
	if err = o.browseMetadata(ctx, r); err != nil {
		return err
	}
	return o.publishGutterRows(ctx, r)
}

// tabState обновляет метаданные и право нового ввода после завершённой проекции.
func (o *desktopOwner) tabState(ctx context.Context, r *desktopRecord) error {
	if err := o.tabMetadata(ctx, r); err != nil {
		return err
	}
	return o.inputState(ctx, r)
}

// inputState подтверждает право следующей правки после проверки защиты WAL.
func (o *desktopOwner) inputState(ctx context.Context, r *desktopRecord) error {
	if o.holdInput {
		return nil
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

// snapLocal переводит native offset в позицию функцией position; offset внутри
// тройки UTF-16, которую native адресует побайтно, привязывается к началу
// единицы, а при up — к её концу. snapped сообщает, что позиция сдвинута.
func snapLocal(offset uint64, up bool, position func(uint64) (document.DocPosition, error)) (mapped document.DocPosition, snapped bool, err error) {
	for step := uint64(0); ; step++ {
		local := offset - step
		if up {
			local = offset + step
		}
		mapped, err = position(local)
		// Внутри тройки не более двух позиций, поэтому достаточно двух шагов.
		if !errors.Is(err, source.ErrInvalidEncoding) || step == 2 || !up && local == 0 {
			return mapped, step != 0, err
		}
	}
}

// unitRange переводит native диапазон, конец которого лежит внутри недопустимой
// единицы проекции, в логический диапазон, охватывающий такие единицы целиком.
func (r *desktopRecord) unitRange(ctx context.Context, start, end uint64) (document.DocRange, error) {
	local := func(offset uint64) (document.DocPosition, error) {
		span, err := r.localRange(ctx, offset, offset)
		return span.Start, err
	}
	lo, _, err := snapLocal(start, false, local)
	if err != nil {
		return document.DocRange{}, err
	}
	hi, _, err := snapLocal(end, true, local)
	if err != nil {
		return document.DocRange{}, err
	}
	return document.DocRange{Start: lo, End: hi}, nil
}

// capture хранит логическое выделение, пока native serial не подтверждает новый ввод.
func (o *desktopOwner) capture(ctx context.Context, r *desktopRecord, s *qt.ViewSnapshot) error {
	if r.editor == nil {
		if s == nil {
			ack, err := o.client.Call(ctx, o.request(r, qt.CaptureViewCommand), nil)
			if err != nil {
				return err
			}
			if ack.Payload == 0 {
				return nil
			}
			snapshot, err := qt.DecodeViewSnapshot(ack)
			if err != nil {
				return err
			}
			s = &snapshot
		}
		return o.captureBrowseView(r, *s, false)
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
	// Native шагает по байтам тройки UTF-16 по одному, поэтому каретка и viewport
	// внутри единицы привязываются к её началу.
	local := func(offset uint64) (document.DocPosition, error) {
		span, err := r.localRange(ctx, offset, offset)
		return span.Start, err
	}
	if state.Selection.Active && s.Serial == r.serial {
		viewport, _, err := snapLocal(s.Viewport, false, local)
		if err != nil {
			return err
		}
		state.Viewport = viewport
		r.xOffset = s.XOffset
		return r.editor.View.Apply(state.Revision, state)
	}
	// Концы непустого выделения привязываются наружу: начало вниз, конец вверх,
	// чтобы выделение накрывало единицу целиком.
	a, anchorSnapped, err := snapLocal(s.Anchor, s.Anchor > s.Caret, local)
	if err != nil {
		return err
	}
	b, caretSnapped, err := snapLocal(s.Caret, s.Caret > s.Anchor, local)
	if err != nil {
		return err
	}
	viewport, _, err := snapLocal(s.Viewport, false, local)
	if err != nil {
		return err
	}
	state.Cursor = b
	state.Viewport = viewport
	state.Selection = view.Selection{}
	if s.Anchor != s.Caret {
		lo, hi := a, b
		if s.Anchor > s.Caret {
			lo, hi = hi, lo
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: lo, End: hi}}
	}
	// Привязанное выделение не совпадает с native, поэтому serial не принимается:
	// editFrame тогда отображает native-позиции правки и сам расширяет её до целой
	// единицы, а не подставляет расширенное логическое выделение.
	if !anchorSnapped && !caretSnapped {
		r.serial = s.Serial
	}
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
		// Конец правки внутри недопустимой единицы проекции (тройки UTF-16, которую
		// native адресует побайтно) не имеет raw-позиции: правка охватывает единицу
		// целиком — начало привязывается вниз, конец вверх.
		widened := false
		if errors.Is(err, source.ErrInvalidEncoding) {
			span, err = r.unitRange(ctx, f.Start, f.End)
			widened = err == nil
		}
		logical := r.editor.View.Snapshot()
		if logical.Selection.Active && r.serial == f.Event.RequestID {
			// Ctrl+A в Windowed может охватывать больше видимой страницы.
			// Такой Commit требует сверки всей проекции и выбора Full/Windowed.
			widened = span != logical.Selection.Range
			span = logical.Selection.Range
			err = nil
		}
		if err == nil {
			err = o.validateFilterEdit(ctx, r, span)
		}
		edit := &desktopEdit{sequence: f.Event.Arg0, origin: f.Event.Arg1, failure: err, widened: widened, provisional: f.Provisional, nativeStart: f.Start, nativeEnd: f.End}
		r.edit = edit
		if err == nil {
			// Native seq локален для пересоздаваемого view. Группу общей истории
			// выбирает Go metadata, иначе первый ввод после фильтра склеится со старым.
			group, groupErr := r.editor.History.NextGroupID(ctx)
			edit.failure = groupErr
			if groupErr == nil {
				edit.proposal, edit.failure = r.editor.BeginEdit(ctx, document.Revision(job.revision), span, group)
			}
		}
		return DesktopEvent{Kind: "EditPending", DocumentID: logical.DocumentID}, nil
	}
	edit := r.edit
	if edit == nil || edit.sequence != f.Event.Arg0 {
		return DesktopEvent{}, document.ErrSequence
	}
	if f.Event.Kind == qt.EditDataEvent {
		if edit.provisional && !r.full && len(edit.nativeText)+len(f.Data) <= 256<<10 {
			edit.nativeText = append(edit.nativeText, f.Data...)
		}
		if r.editor.Root.Format().Encoding != document.UTF8 && !edit.dropped {
			if len(edit.retained)+len(f.Data) > maxRetainedInput {
				edit.retained, edit.dropped = nil, true
			} else {
				edit.retained = append(edit.retained, f.Data...)
			}
		}
		if edit.failure == nil {
			if edit.proposal.Received() != f.Event.Arg1 {
				edit.failure = document.ErrSequence
			} else {
				edit.failure = edit.proposal.Append(ctx, f.Data)
			}
		}
		if !edit.provisional {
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
	beforeRoot := r.editor.Root
	// Удаление может свести части корректной единицы в соседние куски. Префикс до
	// начала диапазона удаление не меняет, поэтому stored offset из прежнего root
	// адресует тот же стык в новом.
	deletion := edit.failure == nil && edit.proposal.Received() == 0
	var deletedAt uint64
	if deletion {
		deletedAt, edit.failure = r.editor.Root.StoredOffsetOf(ctx, edit.proposal.span.Start)
	}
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
		// Выбор режима использует последний снимок governor. Отдельный RPC
		// измерения после каждой буквы задерживал разрешение следующего ввода.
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
	accept := edit.failure == nil && committed && edit.provisional && !edit.widened && !edit.proposal.relocated
	// Native уже разместил каретку внутри сведённой единицы, а Go такую позицию
	// не выдаёт: вместо ACCEPT проекция перестраивается из root.
	if accept && deletion {
		seam, err := r.editor.seamInside(ctx, deletedAt)
		if err != nil {
			return DesktopEvent{}, err
		}
		accept = !seam
	}
	var nextPage *view.ViewportPage
	if accept && !r.full {
		var err error
		nextPage, err = o.rebaseEditedPage(ctx, r, beforeRoot, edit, after)
		if err != nil {
			return DesktopEvent{}, err
		}
	}
	accept = accept && (r.full && keepFull || !r.full && nextPage != nil)
	if accept {
		if err := o.acceptEdit(ctx, r, edit.sequence, after, nextPage); err != nil {
			return DesktopEvent{}, err
		}
	} else if err := o.resolveEdit(ctx, r, edit.sequence, committed); err != nil {
		return DesktopEvent{}, errors.Join(edit.failure, err)
	}
	if !committed && errors.Is(edit.failure, source.ErrUnrepresentable) && edit.proposal != nil {
		handled, err := o.offerUTF8(ctx, r, edit)
		if err != nil {
			return DesktopEvent{}, err
		}
		if handled {
			edit.failure = nil
		}
	}
	// В Full позиции/номера строк обновляет сам Scintilla. Неизменившиеся
	// dirty/title/режим и скрытая глобальная шкала не требуют четырёх ACK
	// после каждой буквы; обычные действия по-прежнему обновляют все metadata.
	update := o.tabState
	if accept && before.Dirty == after.Dirty && !o.lineGutter {
		update = o.inputState
	}
	if err := update(ctx, r); err != nil {
		return DesktopEvent{}, errors.Join(edit.failure, err)
	}
	o.tryStyling(ctx, r, false)
	after = r.editor.Document.Snapshot()
	return DesktopEvent{Kind: "Edited", DocumentID: after.ID, Mode: after.Mode}, edit.failure
}

// offerUTF8 предлагает перевести документ в UTF-8, когда ввод не представим в его
// кодировке, и после согласия повторяет отклонённую правку edit. Возвращает
// handled=true, если правка выполнена либо пользователь отказался от перехода.
func (o *desktopOwner) offerUTF8(ctx context.Context, r *desktopRecord, edit *desktopEdit) (bool, error) {
	e := r.editor
	encoding := e.Root.Format().Encoding
	if encoding == document.UTF8 {
		return false, nil
	}
	// Переход на UTF-8 не меняет stored offsets прежних pieces, поэтому диапазон
	// переносится в новый root через них.
	start, err := e.Root.StoredOffsetOf(ctx, edit.proposal.span.Start)
	if err != nil {
		return false, err
	}
	end, err := e.Root.StoredOffsetOf(ctx, edit.proposal.span.End)
	if err != nil {
		return false, err
	}
	choice, _, err := o.prompt(ctx, r, 9, "Введённый символ не представим в кодировке "+string(encoding)+". Перевести документ в UTF-8 и выполнить ввод?")
	if err != nil || choice == 0 {
		return choice == 0, err
	}
	group, err := e.History.NextGroupID(ctx)
	if err != nil {
		return false, err
	}
	if err = e.ConvertToUTF8(ctx, e.Document.Snapshot().Revision, group); err != nil {
		return false, err
	}
	if edit.dropped {
		// Ввод больше maxRetainedInput не сохранён: документ уже в UTF-8, ввод повторяет пользователь.
		if err = o.project(ctx, r); err != nil {
			return false, err
		}
		_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Документ переведён в UTF-8. Повторите вставку."))
		return true, err
	}
	from, err := e.Root.PositionAtStoredOffset(ctx, start)
	if err != nil {
		return false, err
	}
	to, err := e.Root.PositionAtStoredOffset(ctx, end)
	if err != nil {
		return false, err
	}
	if group, err = e.History.NextGroupID(ctx); err != nil {
		return false, err
	}
	var stream func(func([]byte) error) error
	if len(edit.retained) != 0 {
		stream = func(emit func([]byte) error) error {
			for data := edit.retained; len(data) > 0; {
				n := min(len(data), 256<<10)
				if err := emit(data[:n]); err != nil {
					return err
				}
				data = data[n:]
			}
			return nil
		}
	}
	if err = e.Replace(ctx, e.Document.Snapshot().Revision, document.DocRange{Start: from, End: to}, group, stream); err != nil {
		return false, err
	}
	return true, o.project(ctx, r)
}

// acceptEdit подтверждает native правку sequence командой ACCEPT: native
// сохраняет свою проекцию, а запись принимает ревизию, поколение окна и root
// снимка after.
func (o *desktopOwner) acceptEdit(ctx context.Context, r *desktopRecord, sequence uint64, after document.DocumentSnapshot, page *view.ViewportPage) error {
	var size uint64
	var err error
	if page != nil {
		size = page.WindowMap.Length
	} else {
		size, err = r.editor.UTF8Length(ctx)
	}
	if err != nil {
		return err
	}
	req := o.request(r, qt.AcceptEditCommand)
	req.ExpectedRevision = uint64(after.Revision)
	req.WindowGeneration++
	req.Arg0 = sequence
	req.Arg1 = uint64(after.RootID)
	var data [8]byte
	binary.LittleEndian.PutUint64(data[:], size)
	if _, err = o.client.Call(ctx, req, data[:]); err != nil {
		return err
	}
	r.revision = req.ExpectedRevision
	r.generation = req.WindowGeneration
	r.root = after.RootID
	r.page = page
	return nil
}

// resolveEdit завершает native правку sequence командой Resolve (Arg1 = 1, если
// правка записана в root, иначе 2) и перестраивает проекцию из root.
func (o *desktopOwner) resolveEdit(ctx context.Context, r *desktopRecord, sequence uint64, committed bool) error {
	req := o.request(r, qt.ResolveEditCommand)
	req.Arg0 = sequence
	req.Arg1 = 2
	if committed {
		req.Arg1 = 1
	}
	if _, err := o.client.Call(ctx, req, nil); err != nil {
		return err
	}
	return o.project(ctx, r)
}

// actionAndInput возвращает допуск после всего действия, включая ранний отказ
// или Cancel диалога. Промежуточная проекция Undo/Wrap не допускает следующую
// букву до окончательного согласования состояния и отображённых координат.
func (o *desktopOwner) actionAndInput(ctx context.Context, job desktopJob) (event DesktopEvent, failure error) {
	r := o.records[document.DocumentID(job.document)]
	barrier := false
	switch job.action {
	case qt.SaveAction, qt.SaveAsAction, qt.UndoAction, qt.RedoAction, qt.CutAction, qt.CopyAction, qt.SelectAllAction, qt.WrapAction, qt.RunScriptAction, qt.Base64EncodeAction, qt.Base64DecodeAction, qt.Base64URLEncodeAction, qt.Base64URLDecodeAction:
		barrier = r != nil && r.editor != nil
	}
	if !barrier {
		return o.action(ctx, job)
	}
	o.holdInput = true
	defer func() { o.holdInput = false }()
	event, failure = o.action(ctx, job)
	o.holdInput = false
	if o.records[document.DocumentID(job.document)] == r && r.handle != 0 {
		finish, cancel := worker.Detached(ctx)
		defer cancel()
		failure = errors.Join(failure, o.inputState(finish, r))
	}
	return event, failure
}

// action выполняет действия целого root, а native служит только проекцией.
func (o *desktopOwner) action(ctx context.Context, job desktopJob) (event DesktopEvent, failure error) {
	if job.action == desktopActivate {
		_, err := o.client.Call(ctx, qt.Request{Kind: qt.ActivateWindowCommand}, nil)
		return DesktopEvent{Kind: "ActivatedWindow"}, err
	}
	if job.action == desktopPanelState {
		return DesktopEvent{Kind: "PanelState"}, o.savePanelState(ctx, job.panelState)
	}
	if job.action == qt.ProfileAction {
		return DesktopEvent{Kind: "ProfileApplied", DocumentID: document.DocumentID(job.document)}, o.profileAction(ctx)
	}
	if job.structureRequest != nil {
		return o.structureRequest(ctx, *job.structureRequest)
	}
	if job.action == qt.StructureCursorAction {
		r := o.records[document.DocumentID(job.document)]
		if r == nil {
			return DesktopEvent{}, ErrInvalid
		}
		return o.structureAction(ctx, r, job.action)
	}
	if job.action == desktopExecuteLineCommands {
		return o.executeLineInput(ctx, job)
	}
	if job.action == qt.LineCommandsAction {
		ack, err := o.client.Call(ctx, qt.Request{Kind: qt.LineToggleCommand}, nil)
		if err == nil {
			o.lineGutter = ack.Arg0 == 1
			p := o.profile
			p.Panels.Lines = o.lineGutter
			if err = o.saveAppliedProfile(ctx, p); err != nil {
				return DesktopEvent{Kind: "LineCommandsVisibility", DocumentID: document.DocumentID(job.document)}, err
			}
			id := o.active
			if job.document != 0 {
				id = document.DocumentID(job.document)
			}
			if r := o.records[id]; r != nil {
				o.active = id
				r.gutterGeneration = 0
				err = o.publishGutterRows(ctx, r)
			}
		}
		return DesktopEvent{Kind: "LineCommandsVisibility", DocumentID: document.DocumentID(job.document)}, err
	}
	if job.action == desktopExecuteCommand {
		return o.executeCommandInput(ctx, job)
	}
	if job.action == qt.CommandAction {
		ack, err := o.client.Call(ctx, qt.Request{Kind: qt.CommandToggleCommand}, nil)
		if err == nil {
			p := o.profile
			p.Panels.Commands = ack.Arg0 == 1
			err = o.saveAppliedProfile(ctx, p)
		}
		return DesktopEvent{Kind: "CommandVisibility", DocumentID: document.DocumentID(job.document)}, err
	}

	if job.action == desktopIndexTick {
		return o.indexTick(ctx)
	}
	if job.action == desktopFollowTick {
		err := o.followTick(ctx)
		if err == nil {
			err = o.externalTick(ctx)
		}
		return DesktopEvent{Kind: "FollowTick"}, err
	}
	if job.exportFallback != nil {
		text := "Недостаточно ресурсов для полного буфера обмена. Экспортировать те же результаты в UTF-8 файл?"
		if job.exportFallback.conflictOffer {
			text = "Файл назначения уже существует. Экспортировать те же результаты в другой файл? Прежний временный вывод сохранён в списке незавершённых экспортов."
		}
		choice, _, err := o.prompt(ctx, nil, 4, text)
		if err == nil && choice == 1 {
			err = o.promptResultExport(ctx, *job.exportFallback)
		}
		return DesktopEvent{Kind: "ExportOffered"}, err
	}
	if job.resultRequest != nil {
		if job.resultRequest.Action == qt.ResultsFilterAction {
			return DesktopEvent{Kind: "DerivedQueued", ResultSetID: job.resultRequest.ID}, o.deriveResultAction(ctx, *job.resultRequest)
		}
		if job.resultRequest.Action == qt.ResultsNeighboursAction {
			return DesktopEvent{Kind: "ResultContext", ResultSetID: job.resultRequest.ID}, o.resultNeighbours(ctx, *job.resultRequest)
		}
		if job.resultRequest.Action == qt.ResultsRepeatAction {
			return DesktopEvent{Kind: "SearchStarted"}, o.repeatSearch(ctx, *job.resultRequest)
		}
		if job.resultRequest.Action == qt.ResultsNavigateAction {
			return o.navigateResult(ctx, *job.resultRequest)
		}
		if job.resultRequest.Action >= qt.ResultsExportAllAction && job.resultRequest.Action <= qt.ResultsCopyRangeAction {
			return DesktopEvent{Kind: "ExportQueued", ResultSetID: job.resultRequest.ID}, o.resultExportAction(ctx, *job.resultRequest)
		}
		return DesktopEvent{}, ErrInvalid
	}
	if job.action == desktopStyleStatus {
		styled := job.style
		r := o.records[document.DocumentID(styled.binding.DocumentID)]
		if r == nil || uint64(r.styleLanguage) != styled.binding.Arg1 {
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
	if job.action == qt.ExportRecoveryAction {
		return DesktopEvent{Kind: "ExportRecovery"}, o.offerExportRecovery(ctx)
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
		return o.newDocument(ctx, false)
	}
	if job.action == qt.CloseAction {
		return o.closeAll(ctx)
	}
	if job.action == qt.FindFilesAction {
		r := o.records[document.DocumentID(job.document)]
		if r != nil {
			if r.handle != job.view || r.revision != job.revision || r.generation != job.generation {
				return DesktopEvent{}, document.ErrStale
			}
			o.active = document.DocumentID(job.document)
		}
		return DesktopEvent{Kind: "SearchStarted"}, o.fullSearchAction(ctx, r, job.action)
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
			if err := o.stopIndex(ctx, r); err != nil {
				return DesktopEvent{}, err
			}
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
	if r.editor == nil && job.action == qt.AutoScrollAction {
		job.revision, job.generation, job.snapshot = r.revision, r.generation, nil
	}
	if job.action != qt.SaveAction && job.action != qt.SaveAsAction && (job.revision != r.revision || job.generation != r.generation) {
		if r.editor == nil && r.follow != nil && r.follow.Snapshot().Enabled {
			// Append сохраняет raw позиции и intent клавиши. Снимок прежней страницы
			// не переносится в новую карту; локальные mouse offsets не переигрываются.
			if job.revision >= max(uint64(1), r.followResetRevision) && job.revision <= r.revision {
				switch job.action {
				case qt.NavigateAction, qt.NextPageAction, qt.PreviousPageAction, qt.SeekAction, qt.GoToLineAction, qt.SelectAllAction, qt.CopyAction, qt.WrapAction, qt.FollowAction, qt.AutoScrollAction, qt.FindAction, qt.FindNextAction:
					job.revision, job.generation, job.snapshot = r.revision, r.generation, nil
				default:
					return DesktopEvent{Kind: "Cancelled", DocumentID: r.source.Document.Snapshot().ID}, nil
				}
			} else {
				return DesktopEvent{Kind: "Cancelled", DocumentID: r.source.Document.Snapshot().ID}, nil
			}
		} else {
			return DesktopEvent{}, document.ErrStale
		}
	}
	if r.editor == nil && r.autoScroll {
		switch job.action {
		case qt.NavigateAction, qt.NextPageAction, qt.PreviousPageAction, qt.SeekAction, qt.GoToLineAction, qt.SelectPositionAction, qt.SelectAllAction:
			r.autoScroll = false
			if err := o.browseMetadata(ctx, r); err != nil {
				return DesktopEvent{}, err
			}
		}
	}
	if r.editor == nil {
		if job.snapshot == nil {
			if err := o.capture(ctx, r, nil); err != nil {
				return DesktopEvent{}, err
			}
		} else {
			snapshot := *job.snapshot
			// Shift-click использует глобальный anchor, даже когда native показывает
			// только его обрезанный край на resident странице. selectBrowse применит target.
			if job.action == qt.SelectPositionAction && job.arg&(1<<63) != 0 {
				state := r.source.View.Snapshot()
				anchor := state.Cursor
				if state.Selection.Active {
					anchor = state.Selection.Range.Start
					if anchor == state.Cursor {
						anchor = state.Selection.Range.End
					}
				}
				if _, visible := pageLocal(r.page, anchor); !visible {
					snapshot.Serial = r.serial
				}
			}
			if err := o.capture(ctx, r, &snapshot); err != nil {
				return DesktopEvent{}, err
			}
			r.serial = job.snapshot.Serial
		}
	}
	if job.action == qt.WrapAction {
		err := o.toggleWrap(ctx, r)
		state := r.source.Document.Snapshot()
		return DesktopEvent{Kind: "WrapChanged", DocumentID: state.ID, Mode: state.Mode, Revision: state.Revision}, err
	}
	if job.action == qt.UnfoldAllAction {
		return DesktopEvent{Kind: "JSONChecked", DocumentID: r.source.Document.Snapshot().ID}, o.filterRequestAction(ctx, r, qt.ResetFilterAction, nil)
	}
	if _, scripted := scripting.Builtin(job.action); scripted || job.action == qt.RunScriptAction {
		return o.scriptAction(ctx, r, job.action)
	}
	if job.action >= qt.OnlyAction && job.action <= qt.ResetFilterAction {
		err := o.filterAction(ctx, r, job.action)
		event := DesktopEvent{Kind: "FilterApplied", DocumentID: r.source.Document.Snapshot().ID}
		if r.filter != nil {
			event.SearchRows = r.filter.visible.Stats().Visible
		}
		return event, err
	}
	if job.action == qt.LanguageAction {
		return DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID}, o.selectLanguage(ctx, r, job.arg)
	}
	if r.filter != nil && (job.action == qt.NavigateAction || job.action == qt.NextPageAction || job.action == qt.PreviousPageAction || job.action == qt.SeekAction || job.action == qt.GoToLineAction) {
		err := o.filterNavigation(ctx, r, job)
		return DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID}, err
	}
	if job.action == qt.CloseTabAction {
		event, err := o.closeDocument(ctx, job)
		if err == nil && event.Kind == "Closed" && r.source.Source.ID != 0 && len(o.records) == 0 {
			_, err = o.newDocument(ctx, true)
		}
		return event, err
	}
	if r.filter != nil && r.editor == nil && job.action == qt.PrepareEditAction {
		return o.filterPrepareEdit(ctx, r, job)
	}
	if job.action == qt.FollowAction || job.action == qt.AutoScrollAction || job.action == qt.PrepareEditAction || job.action == qt.BuildIndexAction {
		return o.browseAction(ctx, r, job)
	}
	if r.editor == nil || r.pendingProjection {
		if r.filter != nil && job.action == qt.SelectAllAction {
			state := r.source.View.Snapshot()
			preamble, err := source.Preamble(r.source.Document.Snapshot().Format)
			if err != nil {
				return DesktopEvent{}, err
			}
			size := r.source.Source.Version.Size - uint64(len(preamble))
			if r.source.ReadableBytes.Known {
				size = r.source.ReadableBytes.Value
			}
			state.Selection = view.Selection{Active: size != 0, Range: document.DocRange{Start: document.DocPosition{RootID: r.root, PieceID: 1}, End: document.DocPosition{RootID: r.root, PieceID: 1, Offset: size}}}
			state.Cursor = state.Selection.Range.End
			if err = r.source.View.Apply(state.Revision, state); err != nil {
				return DesktopEvent{}, err
			}
			return DesktopEvent{Kind: "Action", DocumentID: state.DocumentID}, o.restoreBrowseSelection(ctx, r)
		}
		if job.action == qt.SelectPositionAction {
			err := o.selectBrowse(ctx, r, job)
			return DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID}, err
		}
		if job.action == qt.CopyAction {
			err := o.copySelection(ctx, r)
			var native *qt.Error
			if errors.Is(err, worker.ErrNoMemory) || errors.As(err, &native) && native.Status == qt.Resource {
				err = o.exportSelection(ctx, r)
			}
			if errors.Is(err, errClipboardExported) {
				err = nil
			}
			return DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID}, err
		}
		if job.action == qt.HighlightAction {
			o.tryStyling(ctx, r, true)
			return DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID}, o.tabMetadata(ctx, r)
		}
		if job.action == qt.FindAction || job.action == qt.FindNextAction {
			o.active = r.source.Document.Snapshot().ID
			return DesktopEvent{Kind: "SearchStarted"}, o.fullSearchAction(ctx, r, job.action)
		}
		if job.action == qt.NextPageAction || job.action == qt.PreviousPageAction || job.action == qt.NavigateAction || job.action == qt.SeekAction || job.action == qt.GoToLineAction || job.action == qt.SelectAllAction {
			file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
			if file != nil {
				defer func() { failure = errors.Join(failure, o.closeSource(ctx, file)) }()
			}
			if err != nil {
				return DesktopEvent{}, err
			}
			err = o.browsePage(ctx, r, file, job)
			kind := "Browsed"
			if job.action == qt.SelectAllAction {
				kind = "Action"
			}
			return DesktopEvent{Kind: kind, DocumentID: r.source.Document.Snapshot().ID}, err
		}
		return DesktopEvent{}, document.ErrReadOnly
	}
	o.active = r.editor.Document.Snapshot().ID
	if job.action == qt.NavigateAction && r.editor.View.Snapshot().Selection.Active && job.snapshot != nil && job.snapshot.Serial <= r.serial+1 {
		r.serial = job.snapshot.Serial
		job.snapshot = nil
	} else if job.action == qt.SeekAction && !r.full && r.page != nil {
		if _, visible := pageLocal(r.page, r.editor.View.Snapshot().Cursor); visible {
			if err := o.capture(ctx, r, job.snapshot); err != nil {
				return DesktopEvent{}, err
			}
		}
	} else if job.action != qt.SaveAction && job.action != qt.SaveAsAction {
		if err := o.capture(ctx, r, job.snapshot); err != nil {
			return DesktopEvent{}, err
		}
	}
	if r.filter != nil && (job.action == qt.PasteAction || job.action == qt.CutAction) {
		logical := r.editor.View.Snapshot()
		span := document.DocRange{Start: logical.Cursor, End: logical.Cursor}
		if logical.Selection.Active {
			span = logical.Selection.Range
		}
		if err := o.validateFilterEdit(ctx, r, span); err != nil {
			return DesktopEvent{}, err
		}
	}
	var err error
	switch job.action {
	case qt.GoToLineAction, qt.SeekAction:
		err = o.editorSeek(ctx, r, job)
	case qt.SelectAllAction:
		_, err = r.editor.SelectAll(ctx)
		if err == nil {
			err = o.restoreSelection(ctx, r)
		}
	case qt.CopyAction, qt.CutAction:
		err = o.copySelection(ctx, r)
		var native *qt.Error
		if errors.Is(err, worker.ErrNoMemory) || errors.As(err, &native) && native.Status == qt.Resource {
			err = o.exportSelection(ctx, r)
		}
		if errors.Is(err, errClipboardExported) {
			err = nil
			break
		}
		if err == nil && job.action == qt.CutAction {
			state := r.editor.View.Snapshot()
			if state.Selection.Active {
				var group uint64
				group, err = r.editor.History.NextGroupID(ctx)
				if err == nil {
					err = r.editor.Replace(ctx, state.Revision, state.Selection.Range, group, nil)
				}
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
		protectSource := r.externalSeen != nil || r.saveTarget == r.editor.SourcePath
		for errors.Is(err, ErrSaveConflict) {
			kind := uint64(3)
			if protectSource {
				kind = externalChangeDialog
			}
			choice, _, promptErr := o.prompt(ctx, r, kind, "Файл назначения изменился. Правки сохранены в буфере. Сохраните их под другим именем или перечитайте файл.")
			if promptErr != nil {
				return DesktopEvent{}, promptErr
			}
			if choice == 0 {
				err = context.Canceled
				break
			}
			if choice == 2 {
				if r.editor.Document.Snapshot().Dirty {
					confirmed, _, e := o.prompt(ctx, r, 9, "Перечитать файл и отбросить несохранённые изменения этой вкладки?")
					if e != nil {
						return DesktopEvent{}, e
					}
					if confirmed != 1 {
						return DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID}, nil
					}
				}
				return o.reloadDocument(ctx, r)
			}
			var next context.Context
			next, err = o.nextContext(ctx)
			if err != nil {
				break
			}
			if choice == 1 {
				err = o.saveDocument(next, r, true)
			} else if choice == 3 && kind != externalChangeDialog {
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
	case qt.FindAction, qt.FindNextAction:
		err = o.fullSearchAction(ctx, r, job.action)
	case qt.ReplaceAction:
		err = o.replaceQueryAction(ctx, r)
	default:
		err = ErrInvalid
	}
	if job.action != qt.PasteAction {
		// Даже отказ Save/Undo завершает native барьер действия: следующий ввод
		// получает реальное состояние readonly/защиты, а не остаётся заморожен.
		err = errors.Join(err, o.tabState(ctx, r))
	}
	if err == nil && (job.action == qt.SaveAction || job.action == qt.SaveAsAction) {
		o.tryStyling(ctx, r, false)
	}
	state := r.source.Document.Snapshot()
	return DesktopEvent{Kind: "Action", DocumentID: state.ID, Mode: state.Mode}, err
}

// copySelection допускает полный clipboard только после оценки UTF-16 draft и его peak.
func (o *desktopOwner) copySelection(ctx context.Context, r *desktopRecord) (failure error) {
	stream, selected, err := o.selectionStream(r)
	if err != nil || !selected {
		return err
	}
	length, err := view.MeasureCopy(ctx, stream)
	if err != nil {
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
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			abort := o.request(r, qt.ClipboardAbortCommand)
			abort.Arg1 = o.operation
			_, e := o.client.Call(cleanup, abort, nil)
			failure = errors.Join(failure, e)
		}
	}()
	var offset uint64
	if err = stream(ctx, func(data []byte) error {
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
func (o *desktopOwner) newDocument(ctx context.Context, automatic bool) (DesktopEvent, error) {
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
	state := doc.Snapshot()
	if automatic {
		r.blankRevision = state.Revision
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil); err != nil {
		return DesktopEvent{}, err
	}
	return DesktopEvent{Kind: "Opened", DocumentID: state.ID, Mode: state.Mode}, nil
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
			// Шаг — единица проекции, а не руна: недопустимый байт и тройка UTF-16
			// занимают в источнике свою raw-ширину, а не ширину U+FFFD.
			n, size, err := source.NextUnit(f.Encoding, f.Text[offset:], true)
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
