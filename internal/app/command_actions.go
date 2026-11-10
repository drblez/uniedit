package app

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// executeTypedCommand подключает закрытый dispatcher к общим GUI действиям.
// Все CHANGE относятся к полному root; filters/ruler не создают edit transaction.
func (o *desktopOwner) executeTypedCommand(ctx context.Context, r *desktopRecord, cmd command.Command) error {
	if err := cmd.Validate(); err != nil {
		return err
	}
	if r == nil {
		return ErrInvalid
	}
	if r.editor != nil {
		if err := o.capture(ctx, r, nil); err != nil {
			return err
		}
	}
	directFilter := func(action uint64, pattern string, n uint64) error {
		return o.filterRequestAction(ctx, r, action, &filterDirect{predicate: view.LinePredicate{Pattern: pattern, CaseSensitive: true}, contextN: n})
	}
	actions := CommandActions{
		Find: func(ctx context.Context, pattern string) (failure error) {
			query, err := o.commandQuery(ctx, r, pattern, "")
			if err != nil {
				return err
			}
			transferred := false
			defer func() {
				if !transferred && query.memory != nil {
					query.memory.Release()
				}
			}()
			c, err := o.ensureSearches(ctx)
			if err != nil {
				return err
			}
			r.findEmptyRevision = 0
			if err = o.findNextQuery(ctx, c, r, query); err != nil {
				return err
			}
			r.releaseSearchQuery()
			r.findQuery = &query
			transferred = true
			return o.tabMetadata(ctx, r)
		},
		Change: func(ctx context.Context, old, replacement string, all bool) error {
			return o.commandChange(ctx, r, old, replacement, all)
		},
		Locate:  func(ctx context.Context, line uint64) error { return o.commandLocate(ctx, r, line) },
		Only:    func(ctx context.Context, pattern string) error { return directFilter(qt.OnlyAction, pattern, 0) },
		Exclude: func(ctx context.Context, pattern string) error { return directFilter(qt.ExcludeAction, pattern, 0) },
		Context: func(ctx context.Context, n uint64) error { return directFilter(qt.ContextAction, "", n) },
		Reset: func(ctx context.Context) error {
			if err := o.filterAction(ctx, r, qt.ResetFilterAction); err != nil {
				return err
			}
			return o.tabMetadata(ctx, r)
		},
		Columns: func(ctx context.Context, mode command.ColumnsMode) error { return o.commandColumns(ctx, r, mode) },
	}
	return ExecuteCommand(ctx, cmd, actions)
}

// commandQuery удерживает собственную admitted копию literal параметров для
// последующего Find Next; указатели в command history/native transfer не нужны.
func (o *desktopOwner) commandQuery(ctx context.Context, r *desktopRecord, pattern, replacement string) (nativeSearchQuery, error) {
	size, err := document.Add64(uint64(len(pattern)), uint64(len(replacement)))
	if err != nil || size > (math.MaxUint64-(2<<20))/4 {
		return nativeSearchQuery{}, worker.ErrNoMemory
	}
	memory, err := o.admitSearchQuery(ctx, size*4+2<<20)
	if err != nil {
		return nativeSearchQuery{}, err
	}
	return nativeSearchQuery{memory: memory, Pattern: strings.Clone(pattern), Replacement: strings.Clone(replacement), Action: "next", Scope: 1, CurrentDocument: r.source.Document.Snapshot().ID, CaseSensitive: true, BudgetSeconds: 30}, nil
}

// commandLocate передаёт проверенный номер в тот же global GUI LOCATE handler.
func (o *desktopOwner) commandLocate(ctx context.Context, r *desktopRecord, line uint64) (failure error) {
	defer func() {
		if failure == nil {
			failure = o.tabMetadata(ctx, r)
		}
	}()
	if line == 0 {
		return command.ErrSyntax
	}
	job := desktopJob{action: qt.GoToLineAction, line: line, view: r.handle, document: uint64(r.source.Document.Snapshot().ID), revision: r.revision, generation: r.generation}
	if r.filter != nil {
		return o.filterNavigation(ctx, r, job)
	}
	if r.editor != nil {
		return o.editorSeek(ctx, r, job)
	}
	input, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
	if input != nil {
		defer func() { failure = errors.Join(failure, o.closeSource(ctx, input)) }()
	}
	if err != nil {
		return err
	}
	return o.browsePage(ctx, r, input, job)
}

// commandColumns переключает только display-only шкалу, без history/dirty.
func (o *desktopOwner) commandColumns(ctx context.Context, r *desktopRecord, mode command.ColumnsMode) error {
	next := !r.columns
	if mode == command.ColumnsOn {
		next = true
	} else if mode == command.ColumnsOff {
		next = false
	} else if mode != command.ColumnsToggle {
		return command.ErrSyntax
	}
	req := o.request(r, qt.ColumnsCommand)
	if next {
		req.Arg0 = 1
	}
	if r.page != nil && len(r.page.Fragments) > 0 && r.page.Fragments[0].ContinuesBefore {
		req.Arg1 = 1
	}
	if _, err := o.client.Call(ctx, req, nil); err != nil {
		return err
	}
	r.columns = next
	return nil
}

// withCommandInput замораживает producer до whole-root action, как GUI replacement.
// Неуспешная подготовка возвращает прежний input admission той же native версии.
func (o *desktopOwner) withCommandInput(ctx context.Context, r *desktopRecord, run func() error) (failure error) {
	req := o.request(r, qt.InputAdmissionCommand)
	ack, err := o.client.Call(ctx, req, nil)
	if err != nil {
		return err
	}
	if ack.Arg0 > 1 {
		return ErrInvalid
	}
	before := r.editor.Document.Snapshot().Revision
	defer func() {
		if r.editor.Document.Snapshot().Revision != before || r.handle != req.View || r.revision != req.ExpectedRevision || r.generation != req.WindowGeneration {
			return
		}
		if ack.Arg0 == 1 && session.ObserveProtection(r.editor.Log.Snapshot(), time.Now()).BlockInput {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		req.Arg0 = ack.Arg0
		_, err := o.client.Call(cleanup, req, nil)
		failure = errors.Join(failure, err)
	}()
	return run()
}

// commandChange применяет next/all literal к полному root независимо от маски.
// ReadOnly/ресурсная подготовка проверяются до поиска и изменения native selection.
func (o *desktopOwner) commandChange(ctx context.Context, r *desktopRecord, pattern, replacement string, all bool) error {
	if r.editor == nil || r.pendingProjection {
		return document.ErrReadOnly
	}
	if err := r.editor.Writable(r.editor.Document.Snapshot().Revision); err != nil {
		return err
	}
	query, err := o.commandQuery(ctx, r, pattern, replacement)
	if err != nil {
		return err
	}
	if all {
		query.Action = "replace"
		original := r.filter
		before := r.editor.Document.Snapshot().Revision
		// Без EOL в обоих литералах исходные line IDs сохраняются даже у hidden rows.
		if original != nil && !strings.ContainsAny(pattern+replacement, "\r\n") {
			original.editFirst, original.editAfter = 1, 1
		}
		err = o.replaceOwnedQuery(ctx, r, query)
		if original != nil && r.editor.Document.Snapshot().Revision == before {
			original.editFirst, original.editAfter = 0, 0
		}
		if err != nil {
			return err
		}
		_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("CHANGE ALL: весь текущий документ, включая скрытые строки. Отменить замену можно одним Undo."))
		return err
	}
	defer query.memory.Release()
	return o.withCommandInput(ctx, r, func() error {
		span, found, err := o.commandFindSpan(ctx, r, query)
		if err != nil {
			return err
		}
		if !found {
			_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Следующего совпадения до конца документа нет."))
			return err
		}
		original := r.filter
		before := r.editor.Document.Snapshot().Revision
		if original != nil && !strings.ContainsAny(pattern+replacement, "\r\n") {
			original.editFirst, original.editAfter = 1, 1
		}
		group, err := r.editor.History.NextGroupID(ctx)
		if err != nil {
			return err
		}
		err = r.editor.Replace(ctx, before, span, group, func(emit func([]byte) error) error {
			for offset := 0; offset < len(replacement); {
				end := min(offset+64<<10, len(replacement))
				if err := emit([]byte(replacement[offset:end])); err != nil {
					return err
				}
				offset = end
			}
			return nil
		})
		if err != nil {
			if original != nil && r.editor.Document.Snapshot().Revision == before {
				original.editFirst, original.editAfter = 0, 0
			}
			return err
		}
		if err = o.project(ctx, r); err != nil {
			return err
		}
		return o.tabState(ctx, r)
	})
}

// commandFindSpan использует readonly pinned reader и тот же streaming matcher,
// освобождая все I/O owners до State Commit; native selection не меняется.
func (o *desktopOwner) commandFindSpan(ctx context.Context, r *desktopRecord, query nativeSearchQuery) (span document.DocRange, found bool, failure error) {
	c, err := o.ensureSearches(ctx)
	if err != nil {
		return span, false, err
	}
	failure = o.withSearchScanner(ctx, c, query, func(scanner *SearchScanner, scratch *worker.RemoteFile) (failure error) {
		_, snapshots, err := o.captureSearch(ctx, query)
		if err != nil {
			return err
		}
		defer c.releasePins(&desktopSearchSet{snapshots: snapshots})
		snapshot := snapshots[r.source.Document.Snapshot().ID]
		input, err := OpenSearchRoot(ctx, c.pool, c.path, snapshot.root, scratch)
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
		from, err := r.editor.Root.StoredOffsetOf(ctx, r.editor.View.Snapshot().Cursor)
		if err != nil {
			return err
		}
		match, ok, err := search.FindNextInput(ctx, input.Input, scanner.ScanLine, from, false)
		if err != nil {
			return err
		}
		span, found = match.Match.Range, ok
		return nil
	})
	return span, found, failure
}
