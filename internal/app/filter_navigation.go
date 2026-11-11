package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// filterNavigation перемещается по visible ordinal, сохраняя исходные line IDs.
// LOCATE скрытой строки явно снимает ограничения, как переход к hidden result.
func (o *desktopOwner) filterNavigation(ctx context.Context, r *desktopRecord, job desktopJob) (failure error) {
	f := r.filter
	if f == nil {
		return view.ErrFilterInvalid
	}
	if r.editor == nil && job.action == qt.NavigateAction {
		handled, _, err := o.wrappedBrowseStep(ctx, r, job, nil)
		if err != nil || handled {
			return err
		}
	}
	if r.editor != nil {
		if err := o.capture(ctx, r, job.snapshot); err != nil {
			return err
		}
		if job.action == qt.NavigateAction && job.arg&(1<<33) == 0 && uint32(job.arg) != 0x01000010 && uint32(job.arg) != 0x01000011 {
			before, err := r.localPosition(ctx, r.editor.View.Snapshot().Cursor)
			if err != nil {
				return err
			}
			req := o.request(r, qt.NavigateLocalCommand)
			req.Arg0 = uint64(uint32(job.arg))
			if job.arg&(1<<32) != 0 {
				req.Arg1 = 1
			}
			ack, err := o.client.Call(ctx, req, nil)
			snap, decodeErr := qt.DecodeViewSnapshot(ack)
			if err = errors.Join(err, decodeErr); err != nil {
				return err
			}
			if snap.Caret != before {
				r.serial = 0
				if err = o.capture(ctx, r, &snap); err != nil {
					return err
				}
				return o.tabMetadata(ctx, r)
			}
		}
	}
	release, err := o.pool.AcquireBulk(ctx, true)
	if err != nil {
		return err
	}
	defer release()
	input, cleanup, err := o.openFilterInput(ctx, r)
	if cleanup != nil {
		defer func() { failure = errors.Join(failure, cleanup()) }()
	}
	if err != nil {
		return err
	}
	if handled, err := o.wrappedFilterEdge(ctx, r, job, input.Input); err != nil || handled {
		return err
	}
	if r.editor == nil && job.action == qt.NavigateAction && job.arg&(1<<33) == 0 {
		handled, e := o.filterBrowseLocalStep(ctx, r, uint32(job.arg), job.arg&(1<<32) != 0)
		if e != nil || handled {
			return e
		}
	}
	count := f.visible.Stats().Visible
	if count == 0 && job.action != qt.GoToLineAction {
		return nil
	}
	// Локальная visual навигация может пройти несколько исходных строк без
	// перепубликации страницы. Перед её краем синхронизируем ordinal с кареткой.
	if o.wrapped[r.source.Document.Snapshot().ID] {
		state := r.source.View.Snapshot()
		if r.editor != nil {
			state = r.editor.View.Snapshot()
		}
		if local, ok := pageLocal(r.page, state.Cursor); ok {
			for i, segment := range r.page.WindowMap.Segments {
				if local < segment.LocalEnd || i == len(r.page.WindowMap.Segments)-1 && local == segment.LocalEnd {
					number := r.page.Fragments[i].OriginalLine.Number.Value
					if number != 0 {
						f.ordinal, err = f.visible.Rank(ctx, number)
						if err != nil {
							return err
						}
					}
					break
				}
			}
		}
	}
	previousOrdinal, previousOffset := f.ordinal, f.offset
	published := false
	defer func() {
		if !published {
			f.ordinal, f.offset = previousOrdinal, previousOffset
		}
	}()
	f.ordinal = max(uint64(1), f.ordinal)
	f.offset = 0
	var plan *filterCursorPlan
	if job.action == qt.NavigateAction && job.arg&(1<<33) == 0 {
		plan, err = o.filterHorizontalPlan(ctx, r, input.Input, uint32(job.arg))
		if err != nil {
			return err
		}
		if plan != nil {
			logical := r.source.View.Snapshot()
			if r.editor != nil {
				logical = r.editor.View.Snapshot()
			}
			plan.anchor = logical.Cursor
			plan.shift = job.arg&(1<<32) != 0
			if plan.shift && logical.Selection.Active {
				plan.anchor = logical.Selection.Range.Start
				if plan.anchor == logical.Cursor {
					plan.anchor = logical.Selection.Range.End
				}
			}
			f.ordinal, f.offset = plan.ordinal, plan.offset
		}
	}
	if plan == nil {
		switch job.action {
		case qt.GoToLineAction:
			line, e := o.jobLinePrompt(ctx, r, job)
			if e != nil {
				return e
			}
			if line > f.visible.Stats().Lines {
				return errLineAbsent
			}
			visible, e := f.visible.Contains(ctx, line)
			if e != nil {
				return e
			}
			if !visible {
				target, e := filterLineStart(ctx, input.Input, f, line)
				if e != nil {
					return e
				}
				if e = o.resetFilter(ctx, r); e != nil {
					return e
				}
				if r.editor != nil {
					state := r.editor.View.Snapshot()
					state.Cursor = target
					state.Viewport = target
					state.Selection = view.Selection{}
					if e = r.editor.View.Apply(state.Revision, state); e != nil {
						return e
					}
					if !r.full {
						if e = o.project(ctx, r); e != nil {
							return e
						}
					}
					return o.restoreSelection(ctx, r)
				}
				return o.browsePage(ctx, r, input.file, desktopJob{action: qt.NavigateAction, view: r.handle, position: &target})
			}
			f.ordinal, e = f.visible.Rank(ctx, line)
			if e != nil {
				return e
			}
		case qt.SeekAction:
			offset, e := view.OffsetFromNormalized(count-1, job.arg)
			if e != nil {
				return e
			}
			f.ordinal = offset + 1
		case qt.PreviousPageAction:
			f.ordinal -= min(f.ordinal-1, uint64(25))
		case qt.NextPageAction:
			f.ordinal += min(count-f.ordinal, uint64(25))
		case qt.NavigateAction:
			key := uint32(job.arg)
			switch key {
			case 0x01000010:
				f.ordinal = 1
			case 0x01000011:
				f.ordinal = count
			case 0x01000012, 0x01000013, 0x01000016:
				step := uint64(1)
				if key == 0x01000016 {
					step = 25
				}
				f.ordinal -= min(f.ordinal-1, step)
			default:
				step := uint64(1)
				if key == 0x01000017 {
					step = 25
				}
				f.ordinal += min(count-f.ordinal, step)
			}
		}
	}
	f.keepSelection = job.action == qt.SeekAction || job.action == qt.NextPageAction || job.action == qt.PreviousPageAction
	defer func() { f.keepSelection = false }()
	if err = o.publishFilter(ctx, r, f, input.Input); err != nil {
		return err
	}
	published = true
	if plan != nil {
		r.xOffset = 0
		if err = o.restoreFilterCursor(ctx, r, plan); err != nil {
			return err
		}
		if plan.localKey != 0 {
			if r.editor != nil {
				if err = o.restoreSelection(ctx, r); err != nil {
					return err
				}
				req := o.request(r, qt.NavigateLocalCommand)
				req.Arg0 = uint64(plan.localKey)
				ack, e := o.client.Call(ctx, req, nil)
				snap, de := qt.DecodeViewSnapshot(ack)
				if e = errors.Join(e, de); e != nil {
					return e
				}
				span, e := r.localRange(ctx, snap.Caret, snap.Caret)
				if e != nil {
					return e
				}
				plan.cursor = span.Start
			} else {
				plan.cursor, err = r.fileNavigator(input.Input.PrefixReader).StepScalar(ctx, plan.cursor, plan.localKey == 0x01000014)
				if err != nil {
					return err
				}
			}
			if err = o.restoreFilterCursor(ctx, r, plan); err != nil {
				return err
			}
		}
	}
	if r.editor != nil {
		if err = o.restoreSelection(ctx, r); err != nil {
			return err
		}
		return o.tabState(ctx, r)
	}
	if err = o.restoreBrowseSelection(ctx, r); err != nil {
		return err
	}
	return o.tabMetadata(ctx, r)
}
