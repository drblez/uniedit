package app

import (
	"context"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// filterRebuild хранит недеструктивный перенос manual IDs на новую версию.
// old capabilities закрыты; готовая маска открывается readonly только при работе.
type filterRebuild struct {
	chain        view.FilterChain
	old          *desktopFilter
	first, after uint64
	fresh        bool
	mapping      *lineSourceMapping
	reverse      bool
}

// rebuildFilterAfterEdit снимает stale bitmap и перестраивает условия по новому
// root. Сбой/Cancel оставляет новый авторитетный текст доступным в полном виде,
// а pending metadata не разрешает использовать старую маску как актуальную.
func (o *desktopOwner) rebuildFilterAfterEdit(ctx context.Context, r *desktopRecord) error {
	old := r.filter
	if old.reveal {
		// Правка затронула скрытые строки: они раскрываются полным документом.
		return o.resetFilter(ctx, r)
	}
	stale, err := old.chain.MarkStale()
	if err != nil {
		return err
	}
	old.chain = stale
	state := r.editor.Document.Snapshot()
	chain := old.chain
	if chain.Version == math.MaxUint64 {
		return document.ErrOverflow
	}
	chain.Version++
	chain.RootID = state.RootID
	chain.Revision = state.Revision
	chain.State = view.FilterBuilding
	chain.VisibilityGeneration = 0
	chain.ManualExcluded = view.VisibilityIdentity{}
	pending := &filterRebuild{chain: chain, old: old, first: old.editFirst, after: old.editAfter}
	pending.fresh = pending.first != 0
	if pending.first == 0 {
		for move := old.moves; move != nil; move = move.previous {
			if move.from == old.chain.RootID && move.to == state.RootID {
				pending.first, pending.after = move.first, move.after
				if move.mapping != nil {
					pending.first, pending.after = 1, 1
					pending.mapping = move.mapping
				}
				break
			}
			if move.to == old.chain.RootID && move.from == state.RootID {
				pending.first, pending.after = move.first, move.newAfter
				if move.mapping != nil {
					pending.first, pending.after = 1, 1
					pending.mapping = move.mapping
					pending.reverse = true
				}
				break
			}
		}
	}
	if old.manual == nil && pending.first == 0 {
		pending.first, pending.after = 1, 1
	}
	// Restore исходного widget и его обновление из Go root не создают группу history.
	if err := o.resetFilterKeepingMoves(ctx, r); err != nil {
		return err
	}
	r.filterPending = pending
	if pending.first == 0 {
		// Массовое изменение с неоднозначным сопоставлением строк не даёт права
		// приписать старые manual IDs новому тексту. Само изменение уже принято;
		// полный документ доступен, stale metadata сохранена до явного RESET.
		if err := o.tabMetadata(ctx, r); err != nil {
			return err
		}
		_, err := o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Ручные исключения устарели после изменения строк. Показан полный документ; сбросьте фильтры перед новой фильтрацией."))
		return err
	}
	return o.filterApply(ctx, r, qt.OnlyAction, pending, true)
}

// filterMove — только координаты одной принятой правки, без root pin/текста/кэша.
// Undo/Redo того же immutable root используют обратное/прямое сопоставление строк.
type filterMove struct {
	from, to               document.RootID
	first, after, newAfter uint64
	previous               *filterMove
	mapping                *lineSourceMapping
}

// filterPrepareEdit сохраняет семантику фильтра при SourceRoot→автономный root.
// Текст тот же, поэтому manual line IDs переносятся без изменения ordinal.
func (o *desktopOwner) filterPrepareEdit(ctx context.Context, r *desktopRecord, job desktopJob) (DesktopEvent, error) {
	old := r.filter
	current := r.source.View.Snapshot()
	if err := o.resetFilterKeepingMoves(ctx, r); err != nil {
		return DesktopEvent{}, err
	}
	if err := r.source.View.Apply(current.Revision, current); err != nil {
		return DesktopEvent{}, err
	}
	pending := &filterRebuild{chain: old.chain, old: old, first: 1, after: 1}
	r.filterPending = pending
	event, err := o.browseAction(ctx, r, job)
	if err != nil {
		return event, err
	}
	state := r.editor.Document.Snapshot()
	pending.chain.RootID = state.RootID
	pending.chain.Revision = state.Revision
	pending.chain.State = view.FilterBuilding
	pending.chain.VisibilityGeneration = 0
	pending.chain.ManualExcluded = view.VisibilityIdentity{}
	if pending.chain.Version == math.MaxUint64 {
		return event, document.ErrOverflow
	}
	pending.chain.Version++
	return event, o.filterApply(ctx, r, qt.OnlyAction, pending, true)
}

// releaseFilterMoves освобождает численные карты после явного RESET/закрытия.
func releaseFilterMoves(move *filterMove) {
	for move != nil {
		next := move.previous
		if move.mapping != nil {
			move.mapping.close()
		}
		move.previous = nil
		move = next
	}
}
