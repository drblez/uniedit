package app

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// filterCursorPlan задаёт bounded перезагрузку той же длинной исходной строки.
// Cursor восстанавливается после Finish; localKey завершает один шаг за границей.
type filterCursorPlan struct {
	ordinal, offset uint64
	cursor          document.DocPosition
	localKey        uint32
	anchor          document.DocPosition
	shift           bool
}

// filterHorizontalPlan сохраняет глобальную семантику Left/Right/Home/End,
// включая длинные строки и скрытые промежутки, без усечения исходной области.
func (o *desktopOwner) filterHorizontalPlan(ctx context.Context, r *desktopRecord, input search.JobInput, key uint32) (*filterCursorPlan, error) {
	if key != 0x01000010 && key != 0x01000011 && key != 0x01000012 && key != 0x01000014 {
		return nil, nil
	}
	state := r.source.View.Snapshot()
	if r.editor != nil {
		state = r.editor.View.Snapshot()
	}
	local, ok := pageLocal(r.page, state.Cursor)
	if !ok {
		return nil, nil
	}
	var number uint64
	for i, segment := range r.page.WindowMap.Segments {
		if local < segment.LocalEnd || i == len(r.page.WindowMap.Segments)-1 && local == segment.LocalEnd {
			number = r.page.Fragments[i].OriginalLine.Number.Value
			break
		}
	}
	if number == 0 {
		return nil, nil
	}
	f := r.filter
	ordinal, err := f.visible.Rank(ctx, number)
	if err != nil {
		return nil, err
	}
	start, err := filterLineStart(ctx, input, f, number)
	if err != nil {
		return nil, err
	}
	target := state.Cursor
	localKey := uint32(0)
	if key == 0x01000010 {
		target = start
	} else if key == 0x01000011 {
		if r.editor != nil {
			raw, e := r.editor.Root.StoredOffsetOf(ctx, start)
			if e != nil {
				return nil, e
			}
			_, end, _, e := r.editor.lineTarget(ctx, raw, ^uint64(0))
			if e != nil {
				return nil, e
			}
			target, e = r.editor.Root.PositionAtStoredOffset(ctx, end)
			if e != nil {
				return nil, e
			}
		} else {
			target, err = r.fileNavigator(input.PrefixReader).LineEdge(ctx, start, true)
			if err != nil {
				return nil, err
			}
		}
	} else {
		// Native уже пытался сделать этот шаг. Если cursor всё ещё внутри страницы,
		// план нужен лишь при её границе, а не при обычном движении между буквами.
		if key == 0x01000012 && local != 0 || key == 0x01000014 && local != r.page.WindowMap.Length {
			return nil, nil
		}
		localKey = key
		if key == 0x01000014 && len(r.page.Fragments) > 0 && !r.page.Fragments[len(r.page.Fragments)-1].ContinuesAfter {
			if ordinal >= f.visible.Stats().Visible {
				return nil, nil
			}
			ordinal++
			line, e := f.visible.Select(ctx, ordinal)
			if e != nil {
				return nil, e
			}
			next, e := filterLineStart(ctx, input, f, line)
			if e != nil {
				return nil, e
			}
			return &filterCursorPlan{ordinal: ordinal, cursor: next}, nil
		}
	}
	raw, _, err := filterRawRange(ctx, r, document.DocRange{Start: target, End: target})
	if err != nil {
		return nil, err
	}
	first, _, err := filterRawRange(ctx, r, document.DocRange{Start: start, End: start})
	if err != nil {
		return nil, err
	}
	offset := raw
	// Левый контекст позволяет восстановить EOF/Left cursor и не создавать пустой
	// экран у конца длинной строки. UTF-16/surrogate/UTF-8 граница выравнивается.
	if key == 0x01000011 || key == 0x01000012 {
		offset -= min(raw-first, uint64(32<<10))
	}
	if r.editor != nil {
		aligned, e := r.editor.positionBeforeBoundary(ctx, offset)
		if e != nil {
			return nil, e
		}
		offset, e = r.editor.Root.StoredOffsetOf(ctx, aligned)
		if e != nil {
			return nil, e
		}
	} else {
		preamble, e := source.Preamble(input.Format)
		if e != nil {
			return nil, e
		}
		aligned, e := r.fileNavigator(input.PrefixReader).Align(ctx, offset-uint64(len(preamble)), true)
		if e != nil {
			return nil, e
		}
		offset = aligned.Offset + uint64(len(preamble))
	}
	if localKey != 0 && target == start && key == 0x01000012 {
		if ordinal == 1 {
			return nil, nil
		}
		ordinal--
		line, e := f.visible.Select(ctx, ordinal)
		if e != nil {
			return nil, e
		}
		previous, e := filterLineStart(ctx, input, f, line)
		if e != nil {
			return nil, e
		}
		// Переход через скрытый gap выбирает конец предыдущей видимой строки.
		var end document.DocPosition
		if r.editor != nil {
			raw, e := r.editor.Root.StoredOffsetOf(ctx, previous)
			if e != nil {
				return nil, e
			}
			_, at, _, e := r.editor.lineTarget(ctx, raw, ^uint64(0))
			if e != nil {
				return nil, e
			}
			end, e = r.editor.Root.PositionAtStoredOffset(ctx, at)
			if e != nil {
				return nil, e
			}
		} else {
			end, e = r.fileNavigator(input.PrefixReader).LineEdge(ctx, previous, true)
			if e != nil {
				return nil, e
			}
		}
		at, _, e := filterRawRange(ctx, r, document.DocRange{Start: end, End: end})
		if e != nil {
			return nil, e
		}
		prevRaw, _, e := filterRawRange(ctx, r, document.DocRange{Start: previous, End: previous})
		if e != nil {
			return nil, e
		}
		at -= min(at-prevRaw, uint64(32<<10))
		if r.editor != nil {
			p, e := r.editor.positionBeforeBoundary(ctx, at)
			if e != nil {
				return nil, e
			}
			at, e = r.editor.Root.StoredOffsetOf(ctx, p)
			if e != nil {
				return nil, e
			}
		} else {
			preamble, e := source.Preamble(input.Format)
			if e != nil {
				return nil, e
			}
			p, e := r.fileNavigator(input.PrefixReader).Align(ctx, at-uint64(len(preamble)), true)
			if e != nil {
				return nil, e
			}
			at = p.Offset + uint64(len(preamble))
		}
		return &filterCursorPlan{ordinal: ordinal, offset: at, cursor: end}, nil
	}
	return &filterCursorPlan{ordinal: ordinal, offset: offset, cursor: target, localKey: localKey}, nil
}

// restoreFilterCursor восстанавливает logical курсор после новой bounded страницы.
func (o *desktopOwner) restoreFilterCursor(ctx context.Context, r *desktopRecord, plan *filterCursorPlan) error {
	if plan == nil {
		return nil
	}
	state := r.source.View.Snapshot()
	if r.editor != nil {
		state = r.editor.View.Snapshot()
	}
	state.Cursor = plan.cursor
	state.Selection = view.Selection{}
	if plan.shift && plan.anchor != plan.cursor {
		a, _, err := filterRawRange(ctx, r, document.DocRange{Start: plan.anchor, End: plan.anchor})
		if err != nil {
			return err
		}
		b, _, err := filterRawRange(ctx, r, document.DocRange{Start: plan.cursor, End: plan.cursor})
		if err != nil {
			return err
		}
		lo, hi := plan.anchor, plan.cursor
		if a > b {
			lo, hi = hi, lo
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: lo, End: hi}}
	}
	if len(r.page.Fragments) > 0 {
		state.Viewport = r.page.Fragments[0].Range.Start
	}
	if r.editor != nil {
		return r.editor.View.Apply(state.Revision, state)
	}
	return r.source.View.Apply(state.Revision, state)
}

// filterBrowseLocalStep перемещается внутри отображённого UTF-8 concatenation,
// пропуская hidden gaps; source offsets не прибавляются к native byte offsets.
func (o *desktopOwner) filterBrowseLocalStep(ctx context.Context, r *desktopRecord, key uint32, shift bool) (bool, error) {
	if key != 0x01000012 && key != 0x01000014 {
		return false, nil
	}
	state := r.source.View.Snapshot()
	local, ok := pageLocal(r.page, state.Cursor)
	if !ok {
		return false, nil
	}
	right := key == 0x01000014
	if !right && local == 0 || right && local == r.page.WindowMap.Length {
		return false, nil
	}
	anchor := state.Cursor
	if shift && state.Selection.Active {
		anchor = state.Selection.Range.Start
		if anchor == state.Cursor {
			anchor = state.Selection.Range.End
		}
	}
	target := document.DocPosition{}
	found := false
	stride := uint64(1)
	if right && local+1 < r.page.WindowMap.Length && filterPageByte(r.page, local) == '\r' && filterPageByte(r.page, local+1) == '\n' {
		stride = 2
	}
	if !right && local >= 2 && filterPageByte(r.page, local-1) == '\n' && filterPageByte(r.page, local-2) == '\r' {
		stride = 2
	}
	for step := stride; step <= 4; step++ {
		offset := uint64(0)
		if right {
			if step > r.page.WindowMap.Length-local {
				break
			}
			offset = local + step
		} else {
			if step > local {
				break
			}
			offset = local - step
		}
		p, err := r.page.Position(offset, document.Revision(r.revision), r.generation)
		if err == nil {
			target = p
			found = true
			break
		}
	}
	if !found {
		return false, nil
	}
	plan := &filterCursorPlan{cursor: target, anchor: anchor, shift: shift}
	if err := o.restoreFilterCursor(ctx, r, plan); err != nil {
		return true, err
	}
	if err := o.restoreBrowseSelection(ctx, r); err != nil {
		return true, err
	}
	return true, o.tabMetadata(ctx, r)
}

// filterPageByte читает только bounded owned UTF-8 фрагменты для CRLF шага.
func filterPageByte(page *view.ViewportPage, offset uint64) byte {
	for i, segment := range page.WindowMap.Segments {
		if offset >= segment.LocalStart && offset < segment.LocalEnd {
			return page.Fragments[i].Text[offset-segment.LocalStart]
		}
	}
	return 0
}
