package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// wrappedFilterEdge подгружает продолжение той же видимой исходной строки,
// когда visual шаг упёрся в край проекции. Скрытые строки остаются скрытыми;
// левый контекст ограничен 16 КиБ исходных байт, полный поиск конца строки не нужен.
func (o *desktopOwner) wrappedFilterEdge(ctx context.Context, r *desktopRecord, job desktopJob, input search.JobInput) (handled bool, failure error) {
	if r.filter == nil || !o.wrapped[r.source.Document.Snapshot().ID] || job.action != qt.NavigateAction || job.arg&(1<<33) != 0 || r.page == nil || len(r.page.Fragments) == 0 {
		return false, nil
	}
	state := r.source.View.Snapshot()
	if r.editor != nil {
		state = r.editor.View.Snapshot()
	}
	local, ok := pageLocal(r.page, state.Cursor)
	if !ok {
		return false, nil
	}
	key := uint32(job.arg)
	backward := key == 0x01000012 || key == 0x01000013 || key == 0x01000016
	forward := key == 0x01000014 || key == 0x01000015 || key == 0x01000017
	fragment := r.page.Fragments[0]
	if forward {
		fragment = r.page.Fragments[len(r.page.Fragments)-1]
	}
	if !(backward && local == 0 && fragment.ContinuesBefore || forward && local == r.page.WindowMap.Length && fragment.ContinuesAfter) {
		return false, nil
	}
	if !fragment.OriginalLine.Number.Known {
		return false, nil
	}
	f := r.filter
	ordinal, err := f.visible.Rank(ctx, fragment.OriginalLine.Number.Value)
	if err != nil {
		return true, err
	}
	start, err := filterLineStart(ctx, input, f, fragment.OriginalLine.Number.Value)
	if err != nil {
		return true, err
	}
	first, _, err := filterRawRange(ctx, r, document.DocRange{Start: start, End: start})
	if err != nil {
		return true, err
	}
	raw, _, err := filterRawRange(ctx, r, document.DocRange{Start: state.Cursor, End: state.Cursor})
	if err != nil {
		return true, err
	}
	if raw < first {
		return true, document.ErrInvalid
	}
	offset := raw - min(raw-first, uint64(16<<10))
	if r.editor != nil {
		aligned, e := r.editor.positionBeforeBoundary(ctx, offset)
		if e != nil {
			return true, e
		}
		offset, err = r.editor.Root.StoredOffsetOf(ctx, aligned)
	} else {
		preamble, e := source.Preamble(input.Format)
		if e != nil {
			return true, e
		}
		aligned, e := r.fileNavigator(input.PrefixReader).Align(ctx, offset-uint64(len(preamble)), true)
		if e != nil {
			return true, e
		}
		offset = aligned.Offset + uint64(len(preamble))
	}
	if err != nil {
		return true, err
	}
	previousOrdinal, previousOffset, previousKeep := f.ordinal, f.offset, f.keepSelection
	defer func() {
		f.keepSelection = previousKeep
		if failure != nil {
			f.ordinal, f.offset = previousOrdinal, previousOffset
		}
	}()
	f.ordinal, f.offset, f.keepSelection = ordinal, offset, true
	if err = o.publishFilter(ctx, r, f, input); err != nil {
		return true, err
	}
	// Публикация может заменить widget, но не logical anchor и cursor.
	if r.editor != nil {
		if err = r.editor.View.Apply(state.Revision, state); err != nil {
			return true, err
		}
		if err = o.restoreSelection(ctx, r); err != nil {
			return true, err
		}
		if err = o.navigate(ctx, r, job); err != nil {
			return true, err
		}
	} else {
		if err = r.source.View.Apply(state.Revision, state); err != nil {
			return true, err
		}
		if err = o.restoreBrowseSelection(ctx, r); err != nil {
			return true, err
		}
		ack, e := o.client.Call(ctx, o.request(r, qt.CaptureViewCommand), nil)
		if e != nil {
			return true, e
		}
		snapshot, e := qt.DecodeViewSnapshot(ack)
		if e != nil {
			return true, e
		}
		r.serial = snapshot.Serial
		if _, _, err = o.wrappedBrowseStep(ctx, r, job, nil); err != nil {
			return true, err
		}
	}
	return true, o.tabMetadata(ctx, r)
}

// reloadWrappedEditorEdge добавляет контекст со стороны следующего visual шага,
// не сканируя огромную исходную строку до её начала/конца.
func (o *desktopOwner) reloadWrappedEditorEdge(ctx context.Context, r *desktopRecord, key uint32, local uint64) (bool, error) {
	backward := key == 0x01000012 || key == 0x01000013 || key == 0x01000016
	forward := key == 0x01000014 || key == 0x01000015 || key == 0x01000017
	if r.full || r.page == nil || !(backward && local == 0 || forward && local == r.page.WindowMap.Length) {
		return false, nil
	}
	state := r.editor.View.Snapshot()
	offset, err := r.editor.Root.StoredOffsetOf(ctx, state.Cursor)
	if err != nil {
		return false, err
	}
	if backward && offset == 0 || forward && offset == r.editor.Root.Stats().StoredBytes {
		return false, nil
	}
	state.Viewport = state.Cursor
	if err = r.editor.View.Apply(state.Revision, state); err != nil {
		return false, err
	}
	return true, o.project(ctx, r)
}

// captureBrowseView переводит offsets readonly Scintilla в авторитетный SourceRoot.
// Одинаковый serial сохраняет глобальную каретку/выделение вне resident страницы.
func (o *desktopOwner) captureBrowseView(r *desktopRecord, snapshot qt.ViewSnapshot, force bool) error {
	if r.page == nil {
		return document.ErrStale
	}
	if r.page.WindowMap.Length == 0 {
		r.serial = snapshot.Serial
		r.xOffset = snapshot.XOffset
		return nil
	}
	local := func(offset uint64) (document.DocPosition, error) {
		return r.page.Position(offset, document.Revision(r.revision), r.generation)
	}
	viewport, _, err := snapLocal(snapshot.Viewport, false, local)
	if err != nil {
		return err
	}
	state := r.source.View.Snapshot()
	state.Viewport = viewport
	r.xOffset = snapshot.XOffset
	if !force && snapshot.Serial == r.serial {
		return r.source.View.Apply(state.Revision, state)
	}
	anchor, _, err := snapLocal(snapshot.Anchor, snapshot.Anchor > snapshot.Caret, local)
	if err != nil {
		return err
	}
	caret, _, err := snapLocal(snapshot.Caret, snapshot.Caret > snapshot.Anchor, local)
	if err != nil {
		return err
	}
	state.Cursor = caret
	state.Selection = view.Selection{}
	if anchor != caret {
		first, last := anchor, caret
		if snapshot.Anchor > snapshot.Caret {
			first, last = last, first
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: first, End: last}}
	}
	r.serial = snapshot.Serial
	return r.source.View.Apply(state.Revision, state)
}

// wrappedBrowseStep сначала пробует visual шаг в resident проекции. reload указывает
// соседнюю raw позицию для bounded подгрузки; nil nav оставляет границы фильтру.
func (o *desktopOwner) wrappedBrowseStep(ctx context.Context, r *desktopRecord, job desktopJob, nav *view.FileNavigator) (handled bool, reload *document.DocPosition, failure error) {
	if !o.wrapped[r.source.Document.Snapshot().ID] || job.action != qt.NavigateAction {
		return false, nil, nil
	}
	key := uint32(job.arg)
	if job.arg&(1<<33) != 0 && (key == 0x01000010 || key == 0x01000011) {
		return false, nil, nil
	}
	before, err := o.client.Call(ctx, o.request(r, qt.CaptureViewCommand), nil)
	if err != nil {
		return false, nil, err
	}
	snapshot, err := qt.DecodeViewSnapshot(before)
	if err != nil {
		return false, nil, err
	}
	if err = o.captureBrowseView(r, snapshot, false); err != nil {
		return false, nil, err
	}
	cursor := r.source.View.Snapshot().Cursor
	if _, visible := pageLocal(r.page, cursor); !visible {
		if nav == nil {
			return false, nil, nil
		}
		return false, &cursor, nil
	}
	request := o.request(r, qt.NavigateLocalCommand)
	request.Arg0 = uint64(key)
	request.Arg1 = (job.arg >> 32) & 3
	ack, err := o.client.Call(ctx, request, nil)
	after, decodeErr := qt.DecodeViewSnapshot(ack)
	if err = errors.Join(err, decodeErr); err != nil {
		return false, nil, err
	}
	if after.Caret != snapshot.Caret || after.Anchor != snapshot.Anchor {
		previous := r.source.View.Snapshot()
		if err = o.captureBrowseView(r, after, true); err != nil {
			return false, nil, err
		}
		// Shift сохраняет исходный глобальный anchor даже вне resident страницы.
		if job.arg&(1<<32) != 0 {
			next := r.source.View.Snapshot()
			anchor := previous.Cursor
			if previous.Selection.Active {
				anchor = previous.Selection.Range.Start
				if anchor == previous.Cursor {
					anchor = previous.Selection.Range.End
				}
			}
			first, last := anchor, next.Cursor
			if first.Offset > last.Offset {
				first, last = last, first
			}
			next.Selection = view.Selection{Active: first != last, Range: document.DocRange{Start: first, End: last}}
			if err = r.source.View.Apply(next.Revision, next); err != nil {
				return false, nil, err
			}
		}
		return true, nil, o.tabMetadata(ctx, r)
	}
	backward := key == 0x01000012 || key == 0x01000013 || key == 0x01000016
	forward := key == 0x01000014 || key == 0x01000015 || key == 0x01000017
	atEdge := backward && snapshot.Caret == 0 ||
		forward && snapshot.Caret == r.page.WindowMap.Length
	r.serial = after.Serial
	if nav != nil && atEdge {
		next, err := nav.StepScalar(ctx, cursor, forward)
		if err != nil {
			return false, nil, err
		}
		if next != cursor {
			return false, &cursor, nil
		}
	}
	if nav == nil && atEdge {
		return false, nil, nil
	}
	if err = o.captureBrowseView(r, after, true); err != nil {
		return false, nil, err
	}
	return true, nil, o.tabMetadata(ctx, r)
}
