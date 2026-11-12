package app

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// selectionStream закрепляет логический диапазон, не native окно. Каждый проход
// SourceRoot проверяет descriptor до/после, закрывает fd даже после Cancel.
func (o *desktopOwner) selectionStream(r *desktopRecord) (view.CopyStream, bool, error) {
	if r == nil || r.source == nil {
		return nil, false, document.ErrInvalid
	}
	if r.editor != nil && !r.pendingProjection {
		state := r.editor.View.Snapshot()
		if !state.Selection.Active {
			return nil, false, nil
		}
		if r.filter != nil {
			stream, err := o.filterSelectionStream(r, state.Selection.Range)
			return stream, true, err
		}
		return func(ctx context.Context, emit func([]byte) error) error {
			return r.editor.StreamUTF8(ctx, state.Selection.Range, emit)
		}, true, nil
	}
	if r.source.View == nil {
		return nil, false, document.ErrInvalid
	}
	state := r.source.View.Snapshot()
	if !state.Selection.Active {
		return nil, false, nil
	}
	if r.filter != nil {
		stream, err := o.filterSelectionStream(r, state.Selection.Range)
		return stream, true, err
	}
	return func(ctx context.Context, emit func([]byte) error) (failure error) {
		input, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
		if input != nil {
			defer func() { failure = errors.Join(failure, o.closeSource(ctx, input)) }()
		}

		if err != nil {
			return err
		}
		metadata, err := input.SourceMetadata(ctx)
		if err != nil {
			return err
		}
		if !observedBrowseSource(r.source.Source, metadata) {
			return source.ErrStaleSource
		}
		if err = view.StreamSourceSelection(ctx, r.fileNavigator(input), state.Selection.Range, emit); err != nil {
			return err
		}
		metadata, err = input.SourceMetadata(ctx)
		if err != nil {
			return err
		}
		if !observedBrowseSource(r.source.Source, metadata) {
			return source.ErrStaleSource
		}
		return nil
	}, true, nil
}
