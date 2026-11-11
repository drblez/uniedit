package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// prepareLineVisibility строит core/manual/visible нового root до WAL Commit.
// Старые masks/native widget не публикуются и не меняются при resource/cancel отказе.
func (o *desktopOwner) prepareLineVisibility(ctx context.Context, r *desktopRecord, draft LineDraft, plan *command.LinePlan) (func(context.Context) error, func(context.Context) error, error) {
	noop := func(context.Context) error { return nil }
	setAnchor := func() {
		r.gutterAnchor = gutterLineAnchor{root: draft.Root.ID(), raw: draft.CursorRaw, line: draft.CursorLine}
	}
	if !plan.Mutates {
		return func(ctx context.Context) error {
			return o.filterRequestAction(ctx, r, qt.ExcludeAction, &filterDirect{predicate: view.LinePredicate{Pattern: "line ranges", CaseSensitive: true}, excludeRanges: plan.Excluded})
		}, noop, nil
	}
	previous := r.filter
	if previous == nil && len(plan.Excluded) == 0 {
		return func(context.Context) error { setAnchor(); return nil }, noop, nil
	}
	// Команда затронула скрытые строки: после Commit они раскрываются снятием фильтра.
	if previous != nil && previous.reveal && len(plan.Excluded) == 0 {
		return func(ctx context.Context) error {
			setAnchor()
			if err := o.resetFilter(ctx, r); err != nil {
				return err
			}
			return o.tabState(ctx, r)
		}, noop, nil
	}
	if r.filterPending != nil {
		// Незавершённая перестройка фильтра не отклоняет строковые команды: показан
		// полный документ, прежние условия сбрасываются.
		releaseFilterMoves(r.filterPending.old.moves)
		r.filterPending = nil
	}
	mapping, err := newLineSourceMapping(ctx, plan, o.structuredAdmission)
	if err != nil {
		return nil, noop, err
	}
	var prepared *desktopFilter
	installed := false
	abort := func(ctx context.Context) (failure error) {
		if installed {
			return nil
		}
		mapping.close()
		if prepared != nil {
			failure = prepared.close(ctx)
			if prepared.preparedMemory != nil {
				prepared.preparedMemory.Release()
				prepared.preparedMemory = nil
			}
		}
		if failure != nil {
			_, recovery := o.pool.RecoverReadOnly(ctx, o.options.WorkerExecutable)
			failure = errors.Join(failure, recovery)
		}
		return failure
	}
	version := search.SearchVersion{DocumentID: r.source.Document.Snapshot().ID, RootID: draft.Root.ID(), Revision: draft.Revision}
	binding := SearchRootBinding{Version: version, Metadata: platform.ObjectName{Kind: platform.RootObject, ID: uint64(version.DocumentID), Generation: r.editor.Generation}, Root: draft.Root.Reference(), Catalogue: draft.Catalogue.Reference(), Pages: draft.Pages}
	direct := &filterDirect{draft: &binding, prepared: &prepared}
	if len(plan.Excluded) > 0 || previous != nil && previous.manual != nil {
		direct.manual = func(ctx context.Context, line uint64) (bool, error) {
			old, ok := mapping.sourceOf(line)
			if !ok {
				return false, nil
			}
			if sourceExcluded(plan.Excluded, old) {
				return true, nil
			}
			if previous != nil && previous.manual != nil {
				return previous.manual.Contains(ctx, old)
			}
			return false, nil
		}
	}
	if err = o.filterApplyRequest(ctx, r, qt.OnlyAction, nil, true, direct); err != nil {
		return nil, abort, err
	}
	if prepared == nil {
		return nil, abort, ErrInvalid
	}
	move := &filterMove{from: r.editor.Root.ID(), to: draft.Root.ID(), mapping: mapping, previous: prepared.moves}
	publish := func(ctx context.Context) (failure error) {
		if r.editor.Root.ID() != draft.Root.ID() || r.editor.Document.Snapshot().Revision != draft.Revision {
			return document.ErrStale
		}
		// reopen считывает только уже готовые masks; все admission/полные проходы были до Commit.
		release, err := o.pool.AcquireBulk(ctx, true)
		if err != nil {
			return err
		}
		defer release()
		temporary := *r
		temporary.filter = prepared
		input, cleanup, err := o.openFilterInput(ctx, &temporary)
		if cleanup != nil {
			defer func() { failure = errors.Join(failure, cleanup()) }()
		}
		if err != nil {
			return err
		}
		setAnchor()
		if draft.CursorLine > 0 && draft.CursorLine <= prepared.visible.Stats().Lines {
			visible, err := prepared.visible.Contains(ctx, draft.CursorLine)
			if err != nil {
				return err
			}
			if visible {
				prepared.ordinal, err = prepared.visible.Rank(ctx, draft.CursorLine)
				if err != nil {
					return err
				}
				prepared.keepSelection = true
			}
		}
		if err = o.publishFilter(ctx, r, prepared, input.Input); err != nil {
			return err
		}
		prepared.moves = move
		r.filter = prepared
		r.filterPending = nil
		installed = true
		if prepared.preparedMemory != nil {
			defer prepared.preparedMemory.Release()
			prepared.preparedMemory = nil
		}
		o.tryStyling(ctx, r, false)
		return o.tabState(ctx, r)
	}
	return publish, abort, nil
}
