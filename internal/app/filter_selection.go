package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// openFilterInput закрепляет readonly source/root за отдельным worker; caller
// закрывает capabilities до освобождения pin, даже после пользовательского Cancel.
func (o *desktopOwner) openFilterInput(ctx context.Context, r *desktopRecord) (*SearchInput, func() error, error) {
	f := r.filter
	if err := f.openMasks(ctx, o.pool, o.options.StatePath); err != nil {
		return nil, nil, err
	}
	scratchDir, err := o.pool.OpenRootForRole(ctx, worker.BulkRole, o.options.StatePath, []worker.ResourceKey{{Generation: f.generation}})
	if err != nil {
		return nil, func() error { return f.close(context.WithoutCancel(ctx)) }, err
	}
	scratch, err := scratchDir.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 8, Generation: f.generation}, platform.ReadWrite)
	if err != nil {
		return nil, func() error {
			return errors.Join(scratchDir.Close(context.WithoutCancel(ctx)), f.close(context.WithoutCancel(ctx)))
		}, err
	}
	state := r.source.Document.Snapshot()
	_, snapshots, err := o.captureSearch(ctx, nativeSearchQuery{Scope: 1, CurrentDocument: state.ID})
	if err != nil {
		detached, cancel := worker.Detached(ctx)
		defer cancel()
		return nil, nil, errors.Join(err, scratch.Close(detached), scratchDir.Close(detached), f.close(detached))
	}
	snapshot := snapshots[state.ID]
	var input *SearchInput
	cleanup := func() error {
		detached, cancel := worker.Detached(ctx)
		defer cancel()
		var failure error
		if input != nil {
			failure = input.Close(detached)
		}
		if failure != nil {
			_, recovery := o.pool.RecoverReadOnly(detached, o.options.WorkerExecutable)
			failure = errors.Join(failure, recovery)
		}
		if snapshot.pin != nil {
			failure = errors.Join(failure, snapshot.pin.Close())
		}
		failure = errors.Join(failure, scratch.Close(detached), scratchDir.Close(detached), f.close(detached))
		return failure
	}
	if snapshot.pin != nil {
		input, err = OpenSearchRoot(ctx, o.pool, o.options.StatePath, snapshot.root, scratch)
	} else {
		input, err = OpenSearchFile(ctx, o.pool, search.SearchTarget{Path: snapshot.path, Version: snapshot.root.Version}, state.RootID, &snapshot.format, scratch)
	}
	return input, cleanup, err
}

// filterRawRange переводит только глобальные координаты root/source; offsets
// native окна здесь не используются, BOM исключён из DocPosition.
func filterRawRange(ctx context.Context, r *desktopRecord, span document.DocRange) (uint64, uint64, error) {
	if span.Validate() != nil || span.Start.RootID != r.root {
		return 0, 0, document.ErrStale
	}
	if r.editor != nil {
		first, err := r.editor.Root.StoredOffsetOf(ctx, span.Start)
		if err != nil {
			return 0, 0, err
		}
		last, err := r.editor.Root.StoredOffsetOf(ctx, span.End)
		return first, last, err
	}
	preamble, err := source.Preamble(r.source.Document.Snapshot().Format)
	if err != nil {
		return 0, 0, err
	}
	return span.Start.Offset + uint64(len(preamble)), span.End.Offset + uint64(len(preamble)), nil
}

// filterSelectionStream заново читает всю выбранную исходную область, выпуская
// только видимые части. Копирование независимо от размера текущего native окна.
func (o *desktopOwner) filterSelectionStream(r *desktopRecord, span document.DocRange) (view.CopyStream, error) {
	frozen := r.filter
	if frozen == nil {
		return nil, view.ErrFilterInvalid
	}
	return func(ctx context.Context, emit func([]byte) error) (failure error) {
		if r.filter != frozen {
			return view.ErrFilterStale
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
		first, last, err := filterRawRange(ctx, r, span)
		if err != nil {
			return err
		}
		return view.StreamVisibleSelection(ctx, input.Input, frozen.visible, first, last, emit)
	}, nil
}

// validateFilterEdit проверяет весь logical диапазон до BeginEdit/Replace.
// Native selection через hidden gap не даёт разрешения изменить скрытые bytes.
func (o *desktopOwner) validateFilterEdit(ctx context.Context, r *desktopRecord, span document.DocRange) (failure error) {
	if r.filter == nil {
		return nil
	}
	r.filter.reveal = false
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
	first, last, err := filterRawRange(ctx, r, span)
	if err != nil {
		return err
	}
	originalScan := input.Input.Scan
	changedFirst, changedAfter := uint64(0), uint64(0)
	input.Input.Scan = func(ctx context.Context, checkpoint *search.Checkpoint, observe func(uint64, []byte) error, emit func(search.PreparedLine) error) error {
		return originalScan(ctx, checkpoint, observe, func(line search.PreparedLine) error {
			hit := line.RawStart < last && line.NextRaw > first
			if first == last {
				hit = line.RawStart <= first && first < line.NextRaw || first == input.Input.Bytes && line.NextRaw == first && line.EOL == ""
			}
			if hit {
				if changedFirst == 0 {
					changedFirst = line.Number
				}
				changedAfter = line.Number + 1
			}
			return emit(line)
		})
	}
	// Диапазон со скрытыми строками не отклоняет правку: она выполняется над всем
	// диапазоном, а rebuildFilterAfterEdit затем раскрывает строки снятием фильтра.
	if err = view.ValidateVisibleEdit(ctx, input.Input, r.filter.visible, first, last); errors.Is(err, view.ErrHiddenRange) {
		r.filter.reveal = true
	} else if err != nil {
		return err
	}
	if changedFirst == 0 && first == input.Input.Bytes {
		changedFirst = r.filter.visible.Stats().Lines
		changedAfter = changedFirst + 1
	}
	r.filter.editFirst, r.filter.editAfter = changedFirst, changedAfter
	return nil
}
