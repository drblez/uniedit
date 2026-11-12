package app

import (
	"context"
	"errors"
	"math"
	"sort"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// searchFormat переводит явный codec UI, не угадывая legacy и не теряя BOM.
func searchFormat(index uint8) (*document.Format, error) {
	if index == 0 {
		return nil, nil
	}
	formats := []document.Format{{Encoding: document.UTF8, InsertionEOL: document.LF}, {Encoding: document.UTF8, BOM: true, InsertionEOL: document.LF}, {Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}, {Encoding: document.UTF16BE, BOM: true, InsertionEOL: document.LF}, {Encoding: document.CP1251, InsertionEOL: document.LF}, {Encoding: document.CP1252, InsertionEOL: document.LF}, {Encoding: document.KOI8R, InsertionEOL: document.LF}, {Encoding: document.CP866, InsertionEOL: document.LF}}
	if index > uint8(len(formats)) {
		return nil, ErrInvalid
	}
	format := formats[index-1]
	return &format, nil
}

// captureSearch вызывается только action actor: pins/metadata отделяются от
// изменяемых records до передачи writer. При ошибке собственные pins закрываются.
func (o *desktopOwner) captureSearch(ctx context.Context, query nativeSearchQuery) (request search.SearchRequest, snapshots map[document.DocumentID]desktopSearchSnapshot, failure error) {
	request = search.SearchRequest{Pattern: query.Pattern, Regexp: query.Regexp, CaseSensitive: query.CaseSensitive, WholeWord: query.WholeWord, RegexpCallBudget: time.Duration(query.BudgetSeconds) * time.Second}
	switch query.Scope {
	case 1:
		request.Scope = search.CurrentScope
	case 2:
		request.Scope = search.OpenedScope
	case 3:
		request.Scope = search.DirectoryScope
	default:
		return request, nil, ErrInvalid
	}
	snapshots = make(map[document.DocumentID]desktopSearchSnapshot)
	defer func() {
		if failure != nil {
			for _, snapshot := range snapshots {
				if snapshot.pin != nil {
					failure = errors.Join(failure, snapshot.pin.Close())
				}
			}
		}
	}()
	if request.Scope == search.DirectoryScope {
		path, err := source.NormalizePath(o.options.BasePath, query.Directory)
		if err != nil {
			return request, snapshots, err
		}
		request.Directory, request.Recursive = path, query.Recursive
		format, err := searchFormat(query.Encoding)
		if err != nil {
			return request, snapshots, err
		}
		request.DirectoryFormat = format
		return request, snapshots, nil
	}
	ids := make([]document.DocumentID, 0, len(o.records))
	if request.Scope == search.CurrentScope {
		current := query.CurrentDocument
		if current == 0 {
			current = o.active
		}
		if current == 0 {
			return request, snapshots, ErrInvalid
		}
		ids = append(ids, current)
	} else {
		for id, record := range o.records {
			if !record.discard {
				ids = append(ids, id)
			}
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	}
	for _, id := range ids {
		record := o.records[id]
		if record == nil || record.source == nil {
			return request, snapshots, ErrInvalid
		}
		state := record.source.Document.Snapshot()
		version := search.SearchVersion{DocumentID: id, RootID: state.RootID, Revision: state.Revision}
		var snapshot desktopSearchSnapshot
		if record.editor != nil {
			e := record.editor
			pin, err := document.FreezeRoot(ctx, e.Document, e.Root, e.History, e.Generations)
			if err != nil {
				return request, snapshots, err
			}
			snapshot = desktopSearchSnapshot{pin: pin, root: SearchRootBinding{DisplayName: e.SourcePath, Version: version, Metadata: platform.ObjectName{Kind: platform.RootObject, ID: uint64(id), Generation: e.Generation}, Root: e.Root.Reference(), Catalogue: e.Catalogue.Reference(), Pages: e.Pages.Stats().Pages}}
		} else {
			copySource := record.source.Source.Version
			if record.source.ReadableBytes.Known {
				size := record.source.ReadableBytes.Value + uint64Preamble(state.Format)
				if size < copySource.Size {
					copySource.Size = size
					copySource.HasFullHash = false
					copySource.FullHash = [32]byte{}
				}
			}
			version.Source = &copySource
			snapshot = desktopSearchSnapshot{path: record.source.Source.CanonicalPath, format: state.Format, root: SearchRootBinding{Version: version}, prefix: true}
		}
		request.Versions = append(request.Versions, version)
		snapshots[id] = snapshot
	}
	return request, snapshots, nil
}

// startSearch фиксирует уникальный ID и передаёт snapshots coordinator только
// после resource admission; старые наборы и query остаются независимыми.
func (o *desktopOwner) startSearch(ctx context.Context, query nativeSearchQuery) error {
	// Map, версии и pins пропорциональны открытым документам, а не hits.
	count := uint64(1)
	if query.Scope == 2 {
		count = uint64(len(o.records))
	}
	if count > (math.MaxUint64-(2<<20))/4096 {
		return worker.ErrNoMemory
	}
	claim, err := o.admitSearchQuery(ctx, (2<<20)+count*4096)
	if err != nil {
		return err
	}
	defer claim.Release()
	request, snapshots, err := o.captureSearch(ctx, query)
	if err != nil {
		return err
	}
	transferred := false
	defer func() {
		if !transferred {
			for _, snapshot := range snapshots {
				if snapshot.pin != nil {
					_ = snapshot.pin.Close()
				}
			}
		}
	}()
	ctx, err = o.nextContext(ctx)
	if err != nil {
		return err
	}
	request.ID = o.operation
	if request.Validate() != nil {
		return search.ErrInvalid
	}
	lease, err := o.reserve(ctx, false)
	if err != nil {
		return err
	}
	lease.Release()
	if o.searches == nil {
		o.searches = newDesktopSearches(o)
		o.searchesPtr.Store(o.searches)
	}
	o.searchActive.Add(1)
	if o.options.IndexingPolicy != nil {
		o.options.IndexingPolicy.SetForeground(true)
	}
	if err = o.searches.start(ctx, request, snapshots); err != nil {
		if o.searchActive.Add(-1) == 0 && o.options.IndexingPolicy != nil {
			o.options.IndexingPolicy.SetForeground(false)
		}
		return err
	}
	transferred = true
	return nil
}

// releaseSearchQuery снимает ровно один owned допуск после замены/закрытия записи.
func (r *desktopRecord) releaseSearchQuery() {
	if r.findQuery != nil && r.findQuery.memory != nil {
		r.findQuery.memory.Release()
	}
	r.findQuery = nil
}

// ensureSearches запускает coordinator только после подтверждённого допуска pool.
func (o *desktopOwner) ensureSearches(ctx context.Context) (*desktopSearches, error) {
	if o.searches == nil {
		lease, err := o.reserve(ctx, false)
		if err != nil {
			return nil, err
		}
		lease.Release()
		o.searches = newDesktopSearches(o)
		o.searchesPtr.Store(o.searches)
	}
	return o.searches, nil
}

// fullSearchAction использует один query и matcher для Next и всех областей.
// Проверка regexp завершается до создания набора/обхода источников.
func (o *desktopOwner) fullSearchAction(ctx context.Context, r *desktopRecord, action uint64) error {
	query := nativeSearchQuery{}
	owned := false
	if action == qt.FindNextAction && r != nil && r.findQuery != nil {
		query = *r.findQuery
		query.Scope, query.Action = 1, "next"
	} else {
		answer, accepted, err := o.promptSearch(ctx, r, action == qt.FindFilesAction)
		if err != nil || !accepted {
			return err
		}
		query, owned = answer, true
	}
	defer func() {
		if owned && query.memory != nil {
			query.memory.Release()
		}
	}()
	if r != nil {
		query.CurrentDocument = r.source.Document.Snapshot().ID
	}
	if query.Action != "next" && query.Action != "all" || query.Action == "next" && (query.Scope != 1 || r == nil) || query.BudgetSeconds == 0 || query.BudgetSeconds > uint64(math.MaxInt64/int64(time.Second)) {
		return search.ErrInvalid
	}
	c, err := o.ensureSearches(ctx)
	if err != nil {
		return err
	}
	// Диалог уже возвратил owned текст. Ошибка не создаёт пустую вкладку результатов.
	if err = o.withSearchScanner(ctx, c, query, nil); err != nil {
		return err
	}
	if owned && r != nil && query.Scope != 3 {
		r.releaseSearchQuery()
		copy := query
		r.findQuery = &copy
		r.findEmptyRevision = 0
		owned = false
	}
	if query.Action == "all" {
		return o.startSearch(ctx, query)
	}
	return o.findNextQuery(ctx, c, r, query)
}

// repeatSearch берёт семантику старого набора, но фиксирует свежие root pins
// и новый ID; старый набор и его количество результатов не изменяются.
func (o *desktopOwner) repeatSearch(ctx context.Context, request qt.ResultsRequest) error {
	c := o.searches
	if c == nil {
		return document.ErrStale
	}
	c.mu.Lock()
	set := c.sets[request.ID]
	if set == nil || set.closing || set.generation != request.Generation {
		c.mu.Unlock()
		return document.ErrStale
	}
	old := set.request
	c.mu.Unlock()
	query := nativeSearchQuery{Pattern: old.Pattern, Action: "all", Regexp: old.Regexp, CaseSensitive: old.CaseSensitive, WholeWord: old.WholeWord, BudgetSeconds: uint64(old.RegexpCallBudget / time.Second), Directory: old.Directory, Recursive: old.Recursive}
	switch old.Scope {
	case search.CurrentScope:
		query.Scope, query.CurrentDocument = 1, old.Versions[0].DocumentID
	case search.OpenedScope:
		query.Scope = 2
	case search.DirectoryScope:
		query.Scope = 3
		if old.DirectoryFormat != nil {
			for index := uint8(1); index <= 8; index++ {
				f, _ := searchFormat(index)
				if *f == *old.DirectoryFormat {
					query.Encoding = index
					break
				}
			}
		}
	default:
		return search.ErrInvalid
	}
	return o.startSearch(ctx, query)
}
