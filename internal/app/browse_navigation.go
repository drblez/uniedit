package app

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strconv"
	"strings"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// errLineNumber отделяет неверный номер от файлового I/O.
var errLineNumber = errors.New("требуется положительный номер строки")

// errLineAbsent означает отсутствующую исходную строку, а не короткое чтение.
var errLineAbsent = errors.New("исходная строка отсутствует")

// fileNavigator повторно использует ограниченный индекс той же source version.
func (r *desktopRecord) fileNavigator(reader source.ReadAtBackend) *view.FileNavigator {
	if r.navigationIndex == nil {
		r.navigationIndex, _ = source.NewSparseIndex(source.AnchorOrigin{SourceVersion: r.source.Source.Version}, 2<<20)
	}
	return &view.FileNavigator{Reader: reader, Version: r.source.Source.Version, Format: r.source.Document.Snapshot().Format, RootID: r.root, Index: r.navigationIndex}
}

// linePrompt принимает uint64 без ограничения диапазоном Qt int.
func (o *desktopOwner) linePrompt(ctx context.Context, r *desktopRecord) (uint64, error) {
	choice, text, err := o.prompt(ctx, r, 6, "Номер исходной строки (начиная с 1)")
	if err != nil {
		return 0, err
	}
	if choice == 0 {
		return 0, context.Canceled
	}
	line, err := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	if err != nil || line == 0 {
		return 0, errLineNumber
	}
	return line, nil
}

// sourceNavigation изменяет логический view лишь после успешного поиска позиции.
func (o *desktopOwner) sourceNavigation(ctx context.Context, r *desktopRecord, n *view.FileNavigator, state view.ViewState, job desktopJob, offset, size uint64) (document.DocPosition, document.Count, error) {
	var known document.Count
	target, err := n.Align(ctx, offset, false)
	if err != nil {
		return target, known, err
	}
	cursor := state.Cursor
	shift := job.arg&(1<<32) != 0
	switch job.action {
	case qt.SeekAction:
		offset, err = view.OffsetFromNormalized(size, job.arg)
		if err == nil {
			target, err = n.Align(ctx, offset, true)
		}
	case qt.GoToLineAction:
		var line uint64
		line, err = o.jobLinePrompt(ctx, r, job)
		if err == nil {
			target, err = n.LocateLine(ctx, line, nil)
			if errors.Is(err, io.EOF) {
				err = errLineAbsent
			}
			known = document.Count{Known: err == nil, Value: line}
		}
		cursor = target
	case qt.SelectAllAction:
		state.Selection = view.Selection{Active: size != 0, Range: document.DocRange{Start: document.DocPosition{RootID: r.root, PieceID: 1}, End: document.DocPosition{RootID: r.root, PieceID: 1, Offset: size}}}
		cursor = state.Selection.Range.End
		target = state.Viewport
	case qt.NavigateAction:
		key := uint32(job.arg)
		ctrl := job.arg&(1<<33) != 0
		target = cursor
		switch key {
		case 0x01000010, 0x01000011:
			if ctrl {
				target.Offset = 0
				if key == 0x01000011 {
					target.Offset = size
				}
			} else {
				target, err = n.LineEdge(ctx, cursor, key == 0x01000011)
			}
		case 0x01000012, 0x01000014:
			target, err = n.StepScalar(ctx, cursor, key == 0x01000014)
		case 0x01000013, 0x01000015, 0x01000016, 0x01000017:
			delta := int64(1)
			if key == 0x01000013 || key == 0x01000016 {
				delta = -1
			}
			if key == 0x01000016 || key == 0x01000017 {
				delta *= 25
			}
			target, r.verticalGoal, err = n.MoveVertical(ctx, cursor, delta, r.verticalGoal)
		default:
			return target, known, document.ErrInvalid
		}
		if key != 0x01000013 && key != 0x01000015 && key != 0x01000016 && key != 0x01000017 {
			r.verticalGoal = document.Count{}
		}
		cursor = target
	}
	if job.position != nil {
		target = *job.position
		err = nil
	}
	if err != nil {
		return target, known, err
	}
	if job.action == qt.NavigateAction || job.action == qt.GoToLineAction {
		anchor := state.Cursor
		if shift && state.Selection.Active {
			anchor = state.Selection.Range.Start
			if anchor == state.Cursor {
				anchor = state.Selection.Range.End
			}
		}
		state.Selection = view.Selection{}
		if shift && anchor != cursor {
			a, b := anchor, cursor
			if a.Offset > b.Offset {
				a, b = b, a
			}
			state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: a, End: b}}
		}
	}
	state.Cursor = cursor
	state.Viewport = target
	err = r.source.View.Apply(state.Revision, state)
	return target, known, err
}

// restoreBrowseSelection ограничивает только рисунок, сохраняя глобальные границы.
func (o *desktopOwner) restoreBrowseSelection(ctx context.Context, r *desktopRecord) error {
	return o.paintBrowseSelection(ctx, r, true)
}

// paintBrowseSelection может сохранить local scroll при mouse input того же кадра.
func (o *desktopOwner) paintBrowseSelection(ctx context.Context, r *desktopRecord, scroll bool) error {
	state := r.source.View.Snapshot()
	local := func(p document.DocPosition) uint64 {
		if value, ok := pageLocal(r.page, p); ok {
			return value
		}
		if len(r.page.Fragments) > 0 && p.Offset > r.page.Fragments[0].Range.Start.Offset {
			return r.page.WindowMap.Length
		}
		return 0
	}
	req := o.request(r, qt.SetSelectionCommand)
	req.Arg0, req.Arg1 = local(state.Cursor), local(state.Cursor)
	if state.Selection.Active {
		req.Arg0, req.Arg1 = local(state.Selection.Range.Start), local(state.Selection.Range.End)
		if state.Cursor == state.Selection.Range.Start {
			req.Arg0, req.Arg1 = req.Arg1, req.Arg0
		}
	}
	_, err := o.client.Call(ctx, req, nil)
	if err != nil {
		return err
	}
	if !scroll {
		return nil
	}
	req = o.request(r, qt.ScrollViewCommand)
	req.Arg0 = local(state.Viewport)
	req.Arg1 = r.xOffset
	_, err = o.client.Call(ctx, req, nil)
	return err
}

// navigationMetadata передаёт точные raw metadata отдельно от нормализованной шкалы Qt.
func (o *desktopOwner) navigationMetadata(ctx context.Context, r *desktopRecord) error {
	var size, offset uint64
	if r.filter != nil {
		size = r.filter.visible.Stats().Visible
		if size > 0 {
			size--
			offset = max(uint64(1), r.filter.ordinal) - 1
		}
	} else if r.editor != nil && !r.pendingProjection {
		size = r.editor.Root.Stats().StoredBytes
		var err error
		offset, err = r.editor.Root.StoredOffsetOf(ctx, r.editor.View.Snapshot().Viewport)
		if err != nil {
			return err
		}
	} else {
		preamble, err := source.Preamble(r.source.Document.Snapshot().Format)
		if err != nil {
			return err
		}
		size = r.source.Source.Version.Size - uint64(len(preamble))
		if r.source.ReadableBytes.Known {
			size = r.source.ReadableBytes.Value
		}
		offset = r.source.View.Snapshot().Viewport.Offset
	}
	normalized, err := view.NormalizeOffset(size, min(size, offset))
	if err != nil {
		return err
	}
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint64(payload, normalized)
	req := o.request(r, qt.NavigationStateCommand)
	req.Arg0, req.Arg1 = size, min(size, offset)
	if !r.full || r.pendingProjection {
		req.Flags = 1
	}
	_, err = o.client.Call(ctx, req, payload)
	return err
}

// editorSeek навигирует immutable root независимо от native окна и готового индекса.
func (o *desktopOwner) editorSeek(ctx context.Context, r *desktopRecord, job desktopJob) error {
	e := r.editor
	state := e.View.Snapshot()
	var target document.DocPosition
	var err error
	if job.action == qt.SeekAction {
		var offset uint64
		offset, err = view.OffsetFromNormalized(e.Root.Stats().StoredBytes, job.arg)
		if err == nil {
			target, err = e.positionBeforeBoundary(ctx, offset)
		}
	} else {
		var line uint64
		line, err = o.jobLinePrompt(ctx, r, job)
		if err == nil {
			target, err = e.locateLine(ctx, line)
			if err == nil {
				raw, rawErr := e.Root.StoredOffsetOf(ctx, target)
				if rawErr != nil {
					return rawErr
				}
				r.gutterAnchor = gutterLineAnchor{root: e.Root.ID(), raw: raw, line: line}
			}
			if errors.Is(err, io.EOF) {
				err = errLineAbsent
			}
		}
	}
	if err != nil {
		return err
	}
	state.Viewport = target
	if job.action == qt.GoToLineAction {
		state.Cursor = target
		state.Selection = view.Selection{}
	}
	if err = e.View.Apply(state.Revision, state); err != nil {
		return err
	}
	r.keepViewport = true
	defer func() { r.keepViewport = false }()
	if err = o.project(ctx, r); err != nil {
		return err
	}
	return o.navigationMetadata(ctx, r)
}

// locateLine ищет начало заданной строки потоком, CRLF считается одним окончанием.
func (e *Editor) locateLine(ctx context.Context, line uint64) (document.DocPosition, error) {
	if line == 0 {
		return document.DocPosition{}, document.ErrInvalid
	}
	whole, err := e.WholeRange(ctx)
	if err != nil || line == 1 {
		return whole.Start, err
	}
	current, at := uint64(1), uint64(0)
	pending := false
	found := false
	err = e.rawRunes(ctx, 0, e.Root.Stats().StoredBytes, func(r lineRune) error {
		if pending {
			pending = false
			current++
			if r.value == '\n' {
				at = r.end
				if current == line {
					found = true
					return errLineLocated
				}
				return nil
			}
			if current == line {
				found = true
				return errLineLocated
			}
		}
		at = r.end
		if r.value == '\r' {
			pending = true
		} else if r.value == '\n' {
			current++
			if current == line {
				found = true
				return errLineLocated
			}
		}
		return nil
	})
	if errors.Is(err, errLineLocated) {
		err = nil
	}
	if err != nil {
		return document.DocPosition{}, err
	}
	if !found && pending {
		current++
		found = current == line
	}
	if !found {
		return document.DocPosition{}, io.EOF
	}
	return e.positionBeforeBoundary(ctx, at)
}

// adoptBrowseView переносит raw позиции SourceRoot на подготовленную базу той же
// проверенной версии; смена формы показа не теряет cursor/viewport/selection.
func adoptBrowseView(ctx context.Context, r *desktopRecord, e *Editor) error {
	if r.source.View == nil {
		return nil
	}
	old := r.source.View.Snapshot()
	state := e.View.Snapshot()
	var err error
	state.Cursor, err = e.positionBeforeBoundary(ctx, old.Cursor.Offset)
	if err != nil {
		return err
	}
	state.Viewport, err = e.positionBeforeBoundary(ctx, old.Viewport.Offset)
	if err != nil {
		return err
	}
	if old.Selection.Active {
		a, err := e.positionBeforeBoundary(ctx, old.Selection.Range.Start.Offset)
		if err != nil {
			return err
		}
		b, err := e.positionBeforeBoundary(ctx, old.Selection.Range.End.Offset)
		if err != nil {
			return err
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: a, End: b}}
	}
	return e.View.Apply(state.Revision, state)
}

// selectBrowse переводит mouse offset только через WindowMap того же кадра.
// Глобальный anchor сохраняется при Shift/drag, чтения/перезагрузки страницы нет.
func (o *desktopOwner) selectBrowse(ctx context.Context, r *desktopRecord, job desktopJob) error {
	if r.page == nil || job.view != r.handle || job.revision != r.revision || job.generation != r.generation {
		return document.ErrStale
	}
	// BigFileView не знает кодировку и делит тройку UTF-16 на три единицы, поэтому
	// позиция внутри неё привязывается к началу единицы.
	position := func(offset uint64) (document.DocPosition, error) {
		return r.page.Position(offset, document.Revision(r.revision), r.generation)
	}
	target, _, err := snapLocal(uint64(uint32(job.arg)), false, position)
	if err != nil {
		return err
	}
	viewport, _, err := snapLocal((job.arg>>32)&0x7fffffff, false, position)
	if err != nil {
		return err
	}
	state := r.source.View.Snapshot()
	state.Viewport = viewport
	anchor := state.Cursor
	shift := job.arg&(1<<63) != 0
	if shift && state.Selection.Active {
		anchor = state.Selection.Range.Start
		if anchor == state.Cursor {
			anchor = state.Selection.Range.End
		}
	}
	state.Cursor = target
	state.Selection = view.Selection{}
	if shift && anchor != target {
		a, b := anchor, target
		if a.Offset > b.Offset {
			a, b = b, a
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: a, End: b}}
	}
	if err = r.source.View.Apply(state.Revision, state); err != nil {
		return err
	}
	if err := o.paintBrowseSelection(ctx, r, false); err != nil {
		return err
	}
	return o.tabMetadata(ctx, r)
}

// browseCoordinates выводит только доказанные исходные координаты из фрагмента.
// Номер/столбец за пределами известного начала строки остаются Unknown.
func (r *desktopRecord) browseCoordinates() (document.Count, document.Count) {
	if r.editor != nil || r.page == nil || r.source.View == nil {
		return document.Count{}, document.Count{}
	}
	cursor := r.source.View.Snapshot().Cursor
	for _, fragment := range r.page.Fragments {
		if cursor.RootID != fragment.Range.Start.RootID || cursor.PieceID != fragment.Range.Start.PieceID || cursor.Offset < fragment.Range.Start.Offset || cursor.Offset > fragment.Range.End.Offset {
			continue
		}
		line := fragment.OriginalLine.Number
		if fragment.OriginalLine.Start != fragment.Range.Start {
			return line, document.Count{}
		}
		offset, column := fragment.Range.Start.Offset, uint64(1)
		// Шаг — единица проекции: недопустимая единица занимает свою raw-ширину
		// и один столбец, а не ширину U+FFFD.
		for text := fragment.Text; len(text) > 0; {
			if offset == cursor.Offset {
				return line, document.Count{Known: true, Value: column}
			}
			size, count, err := source.NextUnit(fragment.Encoding, text, true)
			if err != nil {
				return line, document.Count{}
			}
			offset += count
			if text[0] == '\t' {
				column += 4 - (column-1)%4
			} else {
				column++
			}
			text = text[size:]
		}
		if offset == cursor.Offset {
			return line, document.Count{Known: true, Value: column}
		}
	}
	return document.Count{}, document.Count{}
}

// jobLinePrompt использует тот же LOCATE handler для GUI и typed command.
func (o *desktopOwner) jobLinePrompt(ctx context.Context, r *desktopRecord, job desktopJob) (uint64, error) {
	if job.line != 0 {
		return job.line, nil
	}
	return o.linePrompt(ctx, r)
}
