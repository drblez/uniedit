package app

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopIndexTick читает одну порцию только после всех foreground очередей.
const desktopIndexTick uint64 = 1<<63 | 4

// stopIndex прекращает дальнейшие порции и подтверждает закрытие своего fd.
func (o *desktopOwner) stopIndex(ctx context.Context, r *desktopRecord) error {
	r.indexRequested = false
	r.indexNext = nil
	if r.indexInput != nil {
		if err := o.closeSource(ctx, r.indexInput); err != nil {
			return err
		}
		r.indexInput = nil
	}
	return nil
}

// indexTick использует существующий bounded SparseIndex, максимум 64 КиБ на
// idle turn. Поиск исключает idle turns; навигация идёт раньше следующей порции.
// Ошибка отключает производную работу, не текст/поиск/историю.
func (o *desktopOwner) indexTick(ctx context.Context) (event DesktopEvent, failure error) {
	event.Kind = "IndexIdle"
	active := false
	defer func() {
		for _, r := range o.records {
			active = active || r.indexRequested
		}
		o.indexActive.Store(active)
	}()
	for _, r := range o.records {
		if !r.indexRequested || r.editor != nil {
			continue
		}
		event.DocumentID = r.source.Document.Snapshot().ID
		if r.indexInput == nil {
			file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
			if file != nil {
				r.indexInput = file
			}
			if err != nil {
				return event, err
			}
		}
		nav := r.fileNavigator(r.indexInput)
		job := source.IndexJob{Reader: r.indexInput, Version: nav.Version, Format: nav.Format, Index: nav.Index, Manual: r.indexManual, Policy: o.options.IndexingPolicy, Verify: func(ctx context.Context) error {
			m, err := r.indexInput.SourceMetadata(ctx)
			if err != nil {
				return err
			}
			if !observedSource(r.source.Source, m) {
				return source.ErrStaleSource
			}
			return nil
		}, Progress: func(progress source.IndexProgress) error {
			if progress.Processed < nav.Version.Size {
				return source.ErrIndexPaused
			}
			return nil
		}}
		progress, err := job.Run(ctx, r.indexNext)
		r.indexNext = progress.Next
		event.Bytes, event.Revision = progress.Processed, r.source.Document.Snapshot().Revision
		if errors.Is(err, source.ErrIndexPaused) && !r.indexManual && o.options.IndexingPolicy != nil && !o.options.IndexingPolicy.Snapshot().Allowed {
			r.indexStatus = "Индекс: автоматический фон выключен"
			failure = o.stopIndex(ctx, r)
			event.Kind = "IndexDisabled"
		} else if err != nil && !errors.Is(err, source.ErrIndexPaused) {
			r.indexStatus = "Индекс: выключен после ошибки; просмотр доступен"
			failure = o.stopIndex(ctx, r)
			if ctx.Err() != nil {
				failure = errors.Join(failure, ctx.Err())
			}
			event.Kind = "IndexDisabled"
		} else if progress.Ready {
			r.indexStatus = "Индекс: готов"
			failure = o.stopIndex(ctx, r)
			event.Kind = "IndexReady"
		} else {
			r.indexStatus = "Индекс: частичный"
			event.Kind = "IndexProgress"
		}
		if failure == nil {
			failure = o.browseMetadata(ctx, r)
		}
		return event, failure
	}
	return event, nil
}
