package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// resultDestination содержит одну metadata строку и ровно один выбранный range.
// Здесь нет массива всех совпадений, даже если они отсутствуют в preview.
type resultDestination struct {
	row    result.ResultRow
	source result.SourceRecord
	match  result.MatchRange
}

// navigation читает только опубликованный префикс. Старый sequence допустим для
// immutable строки того же поколения; будущий sequence и закрытый набор отклоняются.
func (c *desktopSearches) navigation(parent context.Context, request qt.ResultsRequest) (destination resultDestination, failure error) {
	c.mu.Lock()
	set := c.sets[request.ID]
	if set == nil || set.closing || set.generation != request.Generation || request.Sequence > set.sequence || request.Sequence == 0 || request.First >= set.state.Boundary.Rows {
		c.mu.Unlock()
		return destination, document.ErrStale
	}
	state := set.state
	set.readers++
	c.mu.Unlock()
	defer func() { c.mu.Lock(); set.readers--; c.mu.Unlock(); c.collectClosed() }()
	ctx, cancel := context.WithCancel(c.context(parent))
	stop := context.AfterFunc(set.ctx, cancel)
	defer func() { stop(); cancel() }()
	lease, err := c.measure(ctx, worker.ViewportRole, 12<<20)
	if err != nil {
		return destination, err
	}
	defer c.release(lease)
	directory, err := c.pool.OpenRootForRole(ctx, worker.ViewportRole, c.path, []worker.ResourceKey{{Generation: set.generation}})
	if directory != nil {
		defer func() {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			failure = errors.Join(failure, directory.Close(cleanup))
		}()
	}
	if err != nil {
		return destination, err
	}
	var files [6]document.PageBackend
	for index := range files {
		if index == 3 {
			continue
		}
		files[index], err = directory.Object(platform.ObjectName{Kind: platform.CacheObject, ID: uint64(index + 1), Generation: set.generation}, false)
		if err != nil {
			return destination, err
		}
	}
	store, err := result.OpenAtBoundary(ctx, result.Backends{Metadata: files[0], Payload: files[1], Index: files[2]}, state.Identity, state.Boundary.IndexBytes, state.Boundary.Rows)
	if err != nil {
		return destination, err
	}
	ledger, err := result.OpenLedgerAt(ctx, files[4], files[5], state.Identity, state.Ledger)
	if err != nil {
		return destination, err
	}
	rows, err := store.ReadPage(ctx, request.First, 1)
	if err != nil {
		return destination, err
	}
	if len(rows) != 1 {
		return destination, document.ErrStale
	}
	destination.row = rows[0]
	destination.source, err = ledger.ReadSource(ctx, rows[0].SourceID)
	if err != nil {
		return destination, err
	}
	if !sameScopeVersion(rows[0].Version, destination.source.Target.Version) || request.Match >= rows[0].MatchRangesRef.Count {
		return destination, result.ErrInvalid
	}
	err = store.ReadRangePage(ctx, rows[0].MatchRangesRef, request.Match, 1, func(hit result.MatchRange) error { destination.match = hit; return nil })
	if err == nil && (destination.match.Revision != rows[0].Version.Revision || destination.match.Range.Start.RootID != rows[0].Version.RootID) {
		err = result.ErrCorrupt
	}
	return destination, err
}

// navigateResult сохраняет прежний результат при stale; повтор только по явному
// выбору создаёт новый ID. Текст/undo при раскрытии и выделении не меняются.
func (o *desktopOwner) navigateResult(ctx context.Context, request qt.ResultsRequest) (event DesktopEvent, failure error) {
	if o.searches == nil {
		return DesktopEvent{}, document.ErrStale
	}
	destination, err := o.searches.navigation(ctx, request)
	if err != nil {
		return DesktopEvent{}, err
	}
	r, span, err := o.resultRecord(ctx, destination)
	if errors.Is(err, document.ErrStale) || errors.Is(err, source.ErrStaleSource) {
		if markErr := o.searches.markStale(ctx, request.ID, request.Generation); markErr != nil {
			return DesktopEvent{}, markErr
		}
		choice, _, promptErr := o.prompt(ctx, nil, 9, "Источник результата изменился или закрыт. Прежний текст остаётся в панели. Повторить поиск в новый набор?")
		if promptErr != nil {
			return DesktopEvent{}, promptErr
		}
		if choice == 1 {
			return DesktopEvent{Kind: "SearchStarted"}, o.repeatSearch(ctx, request)
		}
		return DesktopEvent{Kind: "ResultStale", ResultSetID: request.ID}, nil
	}
	if err != nil {
		return DesktopEvent{}, err
	}
	if r.filter != nil {
		if err = o.resetFilter(ctx, r); err != nil {
			return DesktopEvent{}, err
		}
	}
	var state view.ViewState
	if r.editor != nil {
		state = r.editor.View.Snapshot()
	} else if r.source.View != nil {
		state = r.source.View.Snapshot()
	} else {
		return DesktopEvent{}, ErrInvalid
	}
	state.Selection = view.Selection{Active: true, Range: span}
	state.Cursor, state.Viewport = span.End, span.Start
	// Результат относится к исходному тексту: снимается ограничение видимости,
	// затем строится обычная root projection, включая ранее скрытый диапазон.
	state.FilterID = 0
	if r.editor != nil {
		if err = r.editor.View.Apply(state.Revision, state); err != nil {
			return DesktopEvent{}, err
		}
		if !r.full {
			err = o.project(ctx, r)
		}
		if err == nil {
			err = o.restoreSelectionWithFlags(ctx, r, qt.RevealSelection)
		}
	} else {
		target := destination.source.Target
		// SourceRoot открытой вкладки имеет собственный root ID, не ID набора.
		target.Version.RootID = r.source.Document.Snapshot().RootID
		target.Version.DocumentID = r.source.Document.Snapshot().ID
		input, openErr := openSearchFile(ctx, o.pool, target, target.Version.RootID, &destination.source.Format, nil, true)
		if input != nil {
			defer func() {
				cleanup, cancel := worker.Detached(ctx)
				defer cancel()
				failure = errors.Join(failure, input.Close(cleanup))
			}()
		}
		if openErr != nil {
			return DesktopEvent{}, openErr
		}
		found := search.FoundMatch{SourceLine: destination.row.SourceLine, Match: search.MappedMatch{Range: span, Revision: state.Revision, UTF8Start: destination.match.UTF8Start.Value, UTF8End: destination.match.UTF8End.Value, RuneColumn: destination.match.RunePosition.Value}}
		if err = o.browseSearchHit(ctx, r, input.file, found); err == nil {
			err = r.source.View.Apply(state.Revision, state)
			if err == nil {
				err = o.navigationMetadata(ctx, r)
			}
		}
	}
	if err != nil {
		return DesktopEvent{}, err
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil); err != nil {
		return DesktopEvent{}, err
	}
	o.active = r.source.Document.Snapshot().ID
	return DesktopEvent{Kind: "ResultNavigated", DocumentID: o.active, ResultSetID: request.ID, Mode: r.source.Document.Snapshot().Mode}, nil
}

// resultRecord доказывает совпадение версии до смены cursor. Disk и dirty buffer
// не подменяют друг друга; открытие отсутствующей вкладки сохраняет explicit codec.
func (o *desktopOwner) resultRecord(ctx context.Context, destination resultDestination) (*desktopRecord, document.DocRange, error) {
	version := destination.source.Target.Version
	if version.Source == nil {
		r := o.records[version.DocumentID]
		if r == nil || r.editor == nil || r.source.Document.Snapshot().RootID != version.RootID || r.source.Document.Snapshot().Revision != version.Revision {
			return nil, document.DocRange{}, document.ErrStale
		}
		span := destination.match.Range
		provenance, err := document.NewProvenance(r.editor.Root)
		if err != nil {
			return nil, span, err
		}
		err = provenance.CheckRange(ctx, span, func(ctx context.Context, piece document.Piece, offset uint64) error {
			return r.editor.Resolver().WithPiece(ctx, piece, func(store *document.ImmutableStore) error {
				return source.CheckPieceBoundary(ctx, store, piece, offset)
			})
		})
		return r, span, err
	}
	metadata, err := (worker.RemoteInspector{Pool: o.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: version.Source.Generation}}}).Inspect(ctx, destination.source.Target.Path)
	if err != nil {
		return nil, document.DocRange{}, errors.Join(source.ErrStaleSource, err)
	}
	// Raw offsets результата остаются допустимы после append того же поколения
	// открытого Browse. Для каталога и Edit строгая проверка не ослабляется.
	observed := observedSource
	if candidate := o.records[version.DocumentID]; candidate != nil && candidate.editor == nil && candidate.source.Source.Version.Generation == version.Source.Generation && uint64(version.Revision) >= candidate.followResetRevision {
		observed = observedBrowseSource
	}
	if !observed(source.FileSource{Version: *version.Source}, metadata) {
		return nil, document.DocRange{}, source.ErrStaleSource
	}
	var r *desktopRecord
	for _, candidate := range o.records {
		if candidate.source.Source.Version.Identity == version.Source.Identity {
			r = candidate
			break
		}
	}
	if r == nil {
		event, err := o.open(ctx, desktopJob{path: destination.source.Target.Path, format: &destination.source.Format})
		if err != nil {
			return nil, document.DocRange{}, err
		}
		r = o.records[event.DocumentID]
	}
	if r == nil || r.source.Document.Snapshot().Dirty || !observed(r.source.Source, metadata) {
		return nil, document.DocRange{}, document.ErrStale
	}
	format := r.source.Document.Snapshot().Format
	if format.Encoding != destination.source.Format.Encoding || format.BOM != destination.source.Format.BOM {
		return nil, document.DocRange{}, document.ErrStale
	}
	if !destination.match.RawStart.Known || !destination.match.RawEnd.Known || !destination.match.UTF8Start.Known || !destination.match.UTF8End.Known {
		return nil, document.DocRange{}, result.ErrCorrupt
	}
	var span document.DocRange
	if r.editor != nil {
		var direct bool
		span, direct, err = directBaseResultRange(ctx, r.editor, *version.Source, destination.source.Format, destination.match)
		if err == nil && !direct {
			span, err = r.editor.MapUTF8Range(ctx, destination.match.UTF8Start.Value, destination.match.UTF8End.Value)
		}
	} else {
		preamble, preErr := source.Preamble(destination.source.Format)
		if preErr != nil || destination.match.RawStart.Value < uint64(len(preamble)) {
			return nil, span, result.ErrCorrupt
		}
		root := r.source.Document.Snapshot().RootID
		span = document.DocRange{Start: document.DocPosition{RootID: root, PieceID: 1, Offset: destination.match.RawStart.Value - uint64(len(preamble))}, End: document.DocPosition{RootID: root, PieceID: 1, Offset: destination.match.RawEnd.Value - uint64(len(preamble))}}
	}
	if err != nil {
		return nil, span, err
	}
	// Повторный stat того же пути замечает замену во время открытия/отображения.
	metadata, err = (worker.RemoteInspector{Pool: o.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: version.Source.Generation}}}).Inspect(ctx, destination.source.Target.Path)
	if err != nil || !observed(source.FileSource{Version: *version.Source}, metadata) {
		return nil, span, errors.Join(source.ErrStaleSource, err)
	}
	return r, span, nil
}

// directBaseResultRange переводит уже сохранённый raw hit только для неизменной
// полной base: hash/store size, source version, BOM, codec и единственный piece
// должны доказать ту же последовательность bytes. Dirty/mixed/частичные roots
// возвращают ok=false и используют общий mapper. Границы scalar проверяются
// локальным чтением; повторного декодирования всего префикса на каждый jump нет.
func directBaseResultRange(ctx context.Context, e *Editor, version source.SourceVersion, format document.Format, hit result.MatchRange) (span document.DocRange, ok bool, err error) {
	if e == nil || e.Root == nil || e.Catalogue == nil || e.Document.Snapshot().Dirty || e.Root.Stats().Pieces != 1 || !e.Expected.HasFullHash || !e.Expected.ObservedEqual(version) || e.Root.Format().Encoding != format.Encoding || e.Root.Format().BOM != format.BOM {
		return span, false, nil
	}
	preamble, err := source.Preamble(format)
	if err != nil {
		return span, false, err
	}
	root := e.Root.ID()
	piece, err := e.Root.PieceAt(ctx, document.DocPosition{RootID: root, PieceID: 1})
	if err != nil {
		return span, false, err
	}
	if uint64(len(preamble)) > version.Size || piece.Kind != document.BasePiece || piece.Encoding != format.Encoding || piece.Start != uint64(len(preamble)) || piece.Length != version.Size-uint64(len(preamble)) || piece.StoreBytes != version.Size {
		return span, false, nil
	}
	descriptor, err := e.Catalogue.Lookup(ctx, piece.StoreID, piece.Generation)
	if err != nil {
		return span, false, err
	}
	if descriptor.Hash != e.Expected.FullHash || descriptor.Bytes != version.Size {
		return span, false, nil
	}
	if !hit.RawStart.Known || !hit.RawEnd.Known || hit.RawStart.Value < uint64(len(preamble)) || hit.RawEnd.Value < hit.RawStart.Value || hit.RawEnd.Value > version.Size {
		return span, false, result.ErrCorrupt
	}
	span = document.DocRange{Start: document.DocPosition{RootID: root, PieceID: 1, Offset: hit.RawStart.Value - uint64(len(preamble))}, End: document.DocPosition{RootID: root, PieceID: 1, Offset: hit.RawEnd.Value - uint64(len(preamble))}}
	provenance, err := document.NewProvenance(e.Root)
	if err != nil {
		return span, false, err
	}
	err = provenance.CheckRange(ctx, span, func(ctx context.Context, piece document.Piece, offset uint64) error {
		return e.Resolver().WithPiece(ctx, piece, func(store *document.ImmutableStore) error {
			return source.CheckPieceBoundary(ctx, store, piece, offset)
		})
	})
	return span, true, err
}

// markStale обновляет только actuality; immutable counts/payload сохраняются.
func (c *desktopSearches) markStale(ctx context.Context, id, generation uint64) error {
	c.nativeMu.Lock()
	defer c.nativeMu.Unlock()
	c.mu.Lock()
	set := c.sets[id]
	if set == nil || set.generation != generation || set.closing {
		c.mu.Unlock()
		return document.ErrStale
	}
	if set.actuality == result.Stale {
		c.mu.Unlock()
		return nil
	}
	if set.sequence == ^uint64(0) {
		c.mu.Unlock()
		return document.ErrOverflow
	}
	set.actuality = result.Stale
	set.sequence++
	metadata := c.metadataLocked(set)
	c.mu.Unlock()
	bytes, err := qt.ResultsStatePayload(metadata)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, qt.Request{Kind: qt.ResultsStateCommand}, bytes)
	return err
}

// refreshResultActuality вызывается actor после действий: метаданные current/
// opened сравниваются с актуальными records, без чтения/пересчёта результатов.
func (o *desktopOwner) refreshResultActuality(ctx context.Context) error {
	if o.searches == nil {
		return nil
	}
	c := o.searches
	c.mu.Lock()
	type staleSet struct{ id, generation uint64 }
	var stale []staleSet
	for _, set := range c.sets {
		if set.closing || set.actuality == result.Stale {
			continue
		}
		for _, version := range set.request.Versions {
			r := o.records[version.DocumentID]
			if r == nil || r.source.Document.Snapshot().RootID != version.RootID || r.source.Document.Snapshot().Revision != version.Revision {
				stale = append(stale, staleSet{set.request.ID, set.generation})
				break
			}
		}
	}
	c.mu.Unlock()
	for _, set := range stale {
		if err := c.markStale(ctx, set.id, set.generation); err != nil && !errors.Is(err, document.ErrStale) {
			return err
		}
	}
	return nil
}
