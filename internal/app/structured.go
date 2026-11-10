package app

import (
	"context"
	"errors"
	"io"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// structuredAdmission привязывает streaming parser к реальному aggregate governor.
func (o *desktopOwner) structuredAdmission(ctx context.Context, n uint64) (func(), error) {
	lease, err := o.admitSearchQuery(ctx, n)
	if err != nil {
		return nil, err
	}
	return lease.Release, nil
}

// withStructuredInput читает весь текущий root или SourceRoot с version fencing.
func (o *desktopOwner) withStructuredInput(ctx context.Context, r *desktopRecord, run func(io.Reader) error) (failure error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.editor != nil && !r.pendingProjection {
		input, err := source.NewRootUTF8Reader(ctx, r.editor.Root, r.editor.Resolver())
		if err != nil {
			return err
		}
		return run(input)
	}
	file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
	if file != nil {
		defer func() { failure = errors.Join(failure, o.closeSource(ctx, file)) }()
	}
	if err != nil {
		return err
	}
	verify := func() error {
		meta, err := file.SourceMetadata(ctx)
		if err != nil {
			return err
		}
		if !observedSource(r.source.Source, meta) {
			return source.ErrStaleSource
		}
		meta, err = (worker.RemoteInspector{Pool: o.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}).Inspect(ctx, r.source.Source.CanonicalPath)
		if err != nil {
			return err
		}
		if !observedSource(r.source.Source, meta) {
			return source.ErrStaleSource
		}
		return nil
	}
	if err = verify(); err != nil {
		return err
	}
	input, err := source.NewFileUTF8Reader(ctx, file, r.source.Source.Version.Size, r.source.Document.Snapshot().Format)
	if err != nil {
		return err
	}
	failure = run(input)
	// После Cancel не начинаем новое metadata I/O с отменённым контекстом:
	// оно могло бы fence общий том уже после завершения parser.
	if err = ctx.Err(); err != nil {
		return errors.Join(failure, err)
	}
	var syntax *structured.SyntaxError
	if failure != nil && !errors.As(failure, &syntax) {
		return failure
	}
	if err = verify(); err != nil {
		return err
	}
	return failure
}

// structuredRange переводит UTF-8 диапазон в DocRange той же полной версии.
func (o *desktopOwner) structuredRange(ctx context.Context, r *desktopRecord, start, end uint64) (span document.DocRange, failure error) {
	if err := ctx.Err(); err != nil {
		return span, err
	}
	if r.editor != nil && !r.pendingProjection {
		p, err := document.NewProvenance(r.editor.Root)
		if err != nil {
			return span, err
		}
		whole, err := p.WholeRange(ctx)
		if err != nil {
			return span, err
		}
		return source.MapRootUTF8Range(ctx, p, whole, r.editor.Resolver(), start, end)
	}
	file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
	if file != nil {
		defer func() { failure = errors.Join(failure, o.closeSource(ctx, file)) }()
	}
	if err != nil {
		return span, err
	}
	meta, err := file.SourceMetadata(ctx)
	if err != nil {
		return span, err
	}
	if !observedSource(r.source.Source, meta) {
		return span, source.ErrStaleSource
	}
	span, err = source.MapFileUTF8Range(ctx, file, r.source.Source.Version.Size, r.source.Document.Snapshot().Format, r.root, start, end)
	if err != nil {
		return span, err
	}
	meta, err = file.SourceMetadata(ctx)
	if err == nil && !observedSource(r.source.Source, meta) {
		err = source.ErrStaleSource
	}
	return span, err
}

// revealStructuredRange раскрывает фильтр и точные исходные координаты результата.
func (o *desktopOwner) revealStructuredRange(ctx context.Context, r *desktopRecord, start, end structured.Position) (failure error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	span, err := o.structuredRange(ctx, r, start.Offset, end.Offset)
	if err != nil {
		return err
	}
	if r.filter != nil {
		if err = o.resetFilter(ctx, r); err != nil {
			return err
		}
	}
	state := r.source.View.Snapshot()
	if r.editor != nil {
		state = r.editor.View.Snapshot()
	}
	state.Cursor = span.End
	state.Viewport = span.Start
	state.Selection = view.Selection{Active: span.Start != span.End, Range: span}
	if r.editor != nil {
		if err = r.editor.View.Apply(state.Revision, state); err != nil {
			return err
		}
		if !r.full {
			return o.project(ctx, r)
		}
		return o.restoreSelectionWithFlags(ctx, r, qt.RevealSelection)
	}
	file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
	if file == nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		failure = errors.Join(failure, file.Close(cleanup))
	}()
	if err != nil {
		return err
	}
	hit := search.FoundMatch{SourceLine: start.Line, Match: search.MappedMatch{Range: span, UTF8Start: start.Offset, UTF8End: end.Offset, RuneColumn: start.Column - 1}}
	if err = o.browseSearchHit(ctx, r, file, hit); err != nil {
		return err
	}
	if err = r.source.View.Apply(state.Revision, state); err != nil {
		return err
	}
	return o.navigationMetadata(ctx, r)
}

// structuredCursor считает UTF-8 prefix до логического cursor без materialize.
func (o *desktopOwner) structuredCursor(ctx context.Context, r *desktopRecord) (result uint64, failure error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var count uint64
	emit := func(data []byte) error {
		var err error
		count, err = document.Add64(count, uint64(len(data)))
		return err
	}
	if r.editor != nil {
		whole, err := r.editor.WholeRange(ctx)
		if err != nil {
			return 0, err
		}
		err = r.editor.StreamUTF8(ctx, document.DocRange{Start: whole.Start, End: r.editor.View.Snapshot().Cursor}, emit)
		return count, err
	}
	file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
	if file == nil {
		return 0, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		failure = errors.Join(failure, file.Close(cleanup))
	}()
	if err != nil {
		return 0, err
	}
	span := document.DocRange{Start: document.DocPosition{RootID: r.root, PieceID: 1}, End: r.source.View.Snapshot().Cursor}
	err = view.StreamSourceSelection(ctx, r.fileNavigator(file), span, emit)
	return count, err
}
