package app

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// withSearchScanner владеет допуском, Bulk lease и двумя derived files одного
// короткого поиска/preflight. callback заимствует scanner/scratch до возврата.
// После отмены старые файлы не удаляются до доказанного Close/Wait.
func (o *desktopOwner) withSearchScanner(ctx context.Context, c *desktopSearches, query nativeSearchQuery, callback func(*SearchScanner, *worker.RemoteFile) error) (failure error) {
	releaseBulk, err := c.pool.AcquireBulk(ctx, true)
	if err != nil {
		return err
	}
	defer releaseBulk()
	defer func() { failure = errors.Join(failure, c.recoverSearchOwners(failure != nil)) }()
	base, err := c.measure(ctx, worker.BulkRole, 14<<20)
	if err != nil {
		return err
	}
	defer c.release(base)
	generation := c.generation.Add(1)
	if generation == 0 || generation == math.MaxUint64 {
		return ErrInvalid
	}
	directory, err := c.pool.OpenRootForRole(ctx, worker.BulkRole, c.path, []worker.ResourceKey{{Generation: generation}})
	var files [2]*worker.RemoteFile
	names := [2]platform.ObjectName{{Kind: platform.CacheObject, ID: 1, Generation: generation}, {Kind: platform.CacheObject, ID: 2, Generation: generation}}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		closed := true
		for i, file := range files {
			if file == nil {
				continue
			}
			err := file.Close(cleanup)
			failure = errors.Join(failure, err)
			if err != nil {
				closed = false
				continue
			}
			if directory != nil {
				failure = errors.Join(failure, directory.RemoveCache(cleanup, names[i]))
			}
		}
		if directory != nil {
			if closed {
				failure = errors.Join(failure, directory.SyncCache(cleanup))
			}
			failure = errors.Join(failure, directory.Close(cleanup))
		}
	}()
	if err != nil {
		return err
	}
	for i, name := range names {
		files[i], err = directory.OpenObject(ctx, name, platform.CreateNew)
		if err != nil {
			return err
		}
	}
	var mu sync.Mutex
	held := uint64(14 << 20)
	admit := func(ctx context.Context, bytes uint64) (func(), error) {
		mu.Lock()
		if bytes > math.MaxUint64-held || c.maxWorking != 0 && (held > c.maxWorking || bytes > c.maxWorking-held) {
			mu.Unlock()
			return nil, worker.ErrNoMemory
		}
		held += bytes
		mu.Unlock()
		lease, err := c.measure(ctx, worker.BulkRole, bytes)
		if err != nil {
			mu.Lock()
			held -= bytes
			mu.Unlock()
			return nil, err
		}
		return func() { c.release(lease); mu.Lock(); held -= bytes; mu.Unlock() }, nil
	}
	request := search.SearchRequest{ID: 1, Pattern: query.Pattern, Regexp: query.Regexp, CaseSensitive: query.CaseSensitive, WholeWord: query.WholeWord, RegexpCallBudget: time.Duration(query.BudgetSeconds) * time.Second, Scope: search.CurrentScope, Versions: []search.SearchVersion{{DocumentID: 1, RootID: 1, Revision: 1}}}
	scanner, err := NewSearchScanner(ctx, request, files[0], files[1], admit)
	if err != nil {
		return err
	}
	defer scanner.Close()
	if callback != nil {
		return callback(scanner, files[0])
	}
	return nil
}

// findNextQuery ищет pinned текущую версию от глобального cursor, затем
// применяет точное выделение. Нулевой hit не возвращается повторно на том же cursor.
func (o *desktopOwner) findNextQuery(ctx context.Context, c *desktopSearches, r *desktopRecord, query nativeSearchQuery) error {
	return o.withSearchScanner(ctx, c, query, func(scanner *SearchScanner, scratch *worker.RemoteFile) (failure error) {
		query.Scope = 1
		request, snapshots, err := o.captureSearch(ctx, query)
		if err != nil {
			return err
		}
		defer c.releasePins(&desktopSearchSet{snapshots: snapshots})
		id := r.source.Document.Snapshot().ID
		snapshot, ok := snapshots[id]
		if !ok {
			return document.ErrStale
		}
		var input *SearchInput
		if snapshot.path == "" {
			input, err = OpenSearchRoot(ctx, c.pool, c.path, snapshot.root, scratch)
		} else {
			input, err = OpenSearchFile(ctx, c.pool, search.SearchTarget{Path: snapshot.path, Version: request.Versions[0]}, snapshot.root.Version.RootID, &snapshot.format, scratch)
		}
		if input != nil {
			defer func() {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				failure = errors.Join(failure, input.Close(cleanup))
			}()
		}
		if err != nil {
			return err
		}
		var state view.ViewState
		if r.editor != nil {
			state = r.editor.View.Snapshot()
		} else if r.source.View != nil {
			state = r.source.View.Snapshot()
		} else {
			return ErrInvalid
		}
		var from uint64
		if r.editor != nil {
			from, err = r.editor.Root.StoredOffsetOf(ctx, state.Cursor)
		} else {
			preamble, preambleErr := source.Preamble(snapshot.format)
			if preambleErr != nil {
				return preambleErr
			}
			from = state.Cursor.Offset + uint64(len(preamble))
		}
		if err != nil {
			return err
		}
		skipEmpty := r.findEmptyRevision == state.Revision && r.findEmpty == state.Cursor
		found, ok, err := search.FindNextInput(ctx, input.Input, scanner.ScanLine, from, skipEmpty)
		if err != nil {
			return err
		}
		if !ok {
			_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Совпадений до конца документа нет. Для поиска с начала переместите курсор в начало."))
			return err
		}
		span := found.Match.Range
		if r.filter != nil {
			if err = o.resetFilter(ctx, r); err != nil {
				return err
			}
			state.FilterID = 0
		}
		if span.Start == span.End {
			r.findEmpty, r.findEmptyRevision = span.Start, state.Revision
		} else {
			r.findEmptyRevision = 0
		}
		state.Selection = view.Selection{Active: true, Range: span}
		state.Cursor, state.Viewport = span.End, span.Start
		if r.editor != nil {
			if err = r.editor.View.Apply(state.Revision, state); err != nil {
				return err
			}
			if !r.full {
				return o.project(ctx, r)
			}
			return o.restoreSelectionWithFlags(ctx, r, qt.RevealSelection)
		}
		if err = o.browseSearchHit(ctx, r, input.file, found); err != nil {
			return err
		}
		if err := r.source.View.Apply(state.Revision, state); err != nil {
			return err
		}
		return o.navigationMetadata(ctx, r)
	})
}

// browseSearchHit готовит ограниченную страницу от точной исходной позиции.
// Старый экран заменяется только после полного Finish; номер строки доказан поиском.
func (o *desktopOwner) browseSearchHit(ctx context.Context, r *desktopRecord, input *worker.RemoteFile, found search.FoundMatch) error {
	if input == nil {
		return document.ErrStale
	}
	state := r.source.Document.Snapshot()
	preamble, err := source.Preamble(state.Format)
	if err != nil {
		return err
	}
	start := found.Match.Range.Start
	size := r.source.Source.Version.Size - uint64(len(preamble))
	if start.RootID != state.RootID || start.PieceID != 1 || start.Offset > size {
		return document.ErrStale
	}
	request := view.ViewportRequest{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision, WindowGeneration: r.generation + 1, Start: start, PageBytes: 256 << 10, FragmentBytes: view.MaxFragmentBytes}
	line := view.LineReference{Start: start, Number: document.Count{Known: true, Value: found.SourceLine}}
	page, err := view.ReadProjection(ctx, input, request, view.RawProjection{PieceID: 1, FileStart: uint64(len(preamble)) + start.Offset, PieceOffset: start.Offset, Length: size - start.Offset, Encoding: state.Format.Encoding, OriginalLine: line, ContinuesBefore: found.Match.RuneColumn != 0}, nil)
	if err != nil {
		return err
	}
	metadata, err := input.SourceMetadata(ctx)
	if err != nil {
		return err
	}
	if !observedSource(r.source.Source, metadata) {
		return source.ErrStaleSource
	}
	command := o.request(r, qt.BeginPageCommand)
	command.WindowGeneration, command.Arg0, command.Arg1 = request.WindowGeneration, uint64(state.RootID), page.WindowMap.Length
	if _, err = o.client.Call(ctx, command, nil); err != nil {
		return err
	}
	r.generation = request.WindowGeneration
	if _, err = o.appendBrowseFragments(ctx, r, &page); err != nil {
		return err
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.FinishPageCommand), nil); err != nil {
		return err
	}
	r.page = &page
	command = o.request(r, qt.SetSelectionCommand)
	command.Arg1 = min(page.WindowMap.Length, found.Match.UTF8End-found.Match.UTF8Start)
	_, err = o.client.Call(ctx, command, nil)
	return err
}
