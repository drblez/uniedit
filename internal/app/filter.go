package app

import (
	"context"
	"encoding/binary"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/command"
	"io"
	"math"
	"sort"
	"strconv"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopFilter владеет derived файлами одного поколения; исходный native view
// и логическое положение сохранены отдельно от bitmap и не являются новым root.
type desktopFilter struct {
	// preparedMemory удерживает peak между pre-Commit подготовкой и native publish.
	preparedMemory        *worker.MemoryLease
	chain                 view.FilterChain
	core, visible, manual *view.VisibilityStore
	directory             *worker.RemoteDirectory
	files                 [8]*worker.RemoteFile
	original              *desktopRecord
	originalView          view.ViewState
	originalMode          document.Mode
	// anchors — необязательный bounded кэш Source checkpoint без working bitmap.
	anchors []search.Checkpoint
	// ordinal/offset описывают начало страницы видимого множества и длинный fragment.
	ordinal, offset      uint64
	editFirst, editAfter uint64
	// reveal отмечает правку диапазона со скрытыми строками: она выполняется над
	// всем диапазоном, а после неё фильтр снимается и строки раскрываются.
	reveal        bool
	moves         *filterMove
	keepSelection bool
	generation    uint64
}

// close подтверждает физические Close всех owned capabilities; при ошибке
// артефакты остаются на диске для инспекции, remove неизвестного owner отсутствует.
func (f *desktopFilter) close(ctx context.Context) error {
	if f == nil {
		return nil
	}
	var failure error
	for i := len(f.files) - 1; i >= 0; i-- {
		if f.files[i] != nil {
			failure = errors.Join(failure, f.files[i].Close(ctx))
		}
	}
	if f.directory != nil {
		failure = errors.Join(failure, f.directory.Close(ctx))
	}
	if failure == nil {
		f.files = [8]*worker.RemoteFile{}
		f.directory = nil
	}
	return failure
}

// filterAction меняет только условия и новую готовую проекцию; ошибка подготовки
// сохраняет прежний фильтр, root, dirty, историю и native buffer.
func (o *desktopOwner) filterAction(ctx context.Context, r *desktopRecord, action uint64) error {
	return o.filterRequestAction(ctx, r, action, nil)
}

// filterRequestAction объединяет GUI dialog и уже проверенные command параметры.
func (o *desktopOwner) filterRequestAction(ctx context.Context, r *desktopRecord, action uint64, direct *filterDirect) error {
	if action == qt.ResetFilterAction {
		if r.filterPending != nil {
			releaseFilterMoves(r.filterPending.old.moves)
			r.filterPending = nil
		}
		return o.resetFilter(ctx, r)
	}
	if r.filterPending != nil {
		if r.filterPending.first == 0 {
			// Устаревшие ручные исключения нельзя перенести на новый текст: они
			// сбрасываются, и новый фильтр применяется к показанному полному документу.
			releaseFilterMoves(r.filterPending.old.moves)
			r.filterPending = nil
		} else if err := o.filterApply(ctx, r, qt.OnlyAction, r.filterPending, true); err != nil {
			return err
		}
	}
	return o.filterApplyRequest(ctx, r, action, nil, false, direct)
}

// filterApply обслуживает GUI и автоматическое перестроение одной семантикой.
func (o *desktopOwner) filterApply(ctx context.Context, r *desktopRecord, action uint64, rebuild *filterRebuild, automatic bool) error {
	return o.filterApplyRequest(ctx, r, action, rebuild, automatic, nil)
}

// filterDirect содержит уже admitted literal параметры, не отдельную семантику.
type filterDirect struct {
	// draft/prepared отделяют подготовку нового root от единственного WAL Commit.
	draft         *SearchRootBinding
	prepared      **desktopFilter
	manual        func(context.Context, uint64) (bool, error)
	excludeRanges []command.LineRange
	// excludeFirst/After задают уже проверенные исходные строки [first,after), не pattern.
	excludeFirst, excludeAfter uint64
	predicate                  view.LinePredicate
	contextN                   uint64
}

// filterApplyRequest обрабатывает одни и те же root/mask jobs для GUI и command.
func (o *desktopOwner) filterApplyRequest(ctx context.Context, r *desktopRecord, action uint64, rebuild *filterRebuild, automatic bool, direct *filterDirect) (failure error) {
	stage := "Настройка фильтра"
	defer func() {
		if failure != nil {
			failure = &filterFailure{stage: stage, cause: failure}
		}
	}()

	if action == qt.ResetFilterAction {
		return o.resetFilter(ctx, r)
	}
	if r.pendingProjection || r.hidden != nil {
		return worker.ErrResourceBlocked
	}
	if r.editor != nil {
		if err := o.capture(ctx, r, nil); err != nil {
			return err
		}
	}
	state := r.source.Document.Snapshot()
	if direct != nil && direct.draft != nil {
		state.RootID = direct.draft.Version.RootID
		state.Revision = direct.draft.Version.Revision
	}
	chain, err := view.NewFilterChain(uint64(state.ID), state.RootID, state.Revision)
	if err != nil {
		return err
	}
	previous := r.filter
	if previous != nil {
		chain = previous.chain
	}
	if rebuild != nil {
		chain = rebuild.chain
	}
	if direct != nil && direct.draft != nil {
		if chain.Version == math.MaxUint64 {
			return document.ErrOverflow
		}
		chain.Version++
		chain.RootID = state.RootID
		chain.Revision = state.Revision
		chain.State = view.FilterBuilding
		chain.VisibilityGeneration = 0
		chain.ManualExcluded = view.VisibilityIdentity{}
	}
	var predicate view.LinePredicate
	if !automatic {
		switch action {
		case qt.OnlyAction, qt.ExcludeAction:
			if direct != nil {
				predicate = direct.predicate
			} else {
				mode := uint64(3)
				if action == qt.ExcludeAction {
					mode = 4
				}
				query, accepted, err := o.promptSearchMode(ctx, r, mode)
				if err != nil {
					return err
				}
				if !accepted {
					return nil
				}
				if query.memory != nil {
					defer query.memory.Release()
				}
				if query.Regexp || query.WholeWord || query.Scope != 1 {
					return view.ErrFilterInvalid
				}
				predicate = view.LinePredicate{Pattern: query.Pattern, CaseSensitive: query.CaseSensitive}
			}
			if action == qt.OnlyAction {
				chain, err = chain.Only(predicate)
			}
		case qt.ContextAction:
			n := uint64(0)
			if direct != nil {
				n = direct.contextN
			} else {
				choice, text, e := o.prompt(ctx, r, 13, "Число строк контекста (0 или больше)")
				if e != nil {
					return e
				}
				if choice == 0 {
					return nil
				}
				n, e = strconv.ParseUint(text, 10, 64)
				if e != nil {
					return view.ErrFilterInvalid
				}
			}
			chain, err = chain.Context(n)
		default:
			return view.ErrFilterInvalid
		}
	}
	if err != nil {
		return err
	}
	if err = o.stopIndex(ctx, r); err != nil {
		return err
	}
	if r.follow != nil {
		if err = o.stopFollow(ctx, r); err != nil {
			return err
		}
	}
	stage = "Допуск ресурсов фильтра"
	release, err := o.pool.AcquireBulk(ctx, true)
	if err != nil {
		return err
	}
	defer release()
	memory, err := o.admitSearchQuery(ctx, 36<<20)
	if err != nil {
		return err
	}
	memoryTransferred := false
	defer func() {
		if !memoryTransferred {
			memory.Release()
		}
	}()
	if err = o.stateDirectory(ctx); err != nil {
		return err
	}
	if o.namespace > math.MaxUint64-4 {
		return document.ErrOverflow
	}
	o.namespace += 4
	f := &desktopFilter{chain: chain, generation: o.namespace ^ (uint64(1) << 61)}
	published := false
	defer func() {
		if !published {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			failure = errors.Join(failure, f.close(cleanup))
		}
	}()
	if previous != nil {
		if err = previous.openMasks(ctx, o.pool, o.options.StatePath); err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			failure = errors.Join(failure, previous.close(cleanup))
		}()
	}
	stage = "Открытие хранилища фильтра"
	f.directory, err = o.pool.OpenRootForRole(ctx, worker.BulkRole, o.options.StatePath, []worker.ResourceKey{{Generation: f.generation}})
	if err != nil {
		return err
	}
	stage = "Создание файлов маски"
	for i := range f.files {
		f.files[i], err = f.directory.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: f.generation}, platform.CreateNew)
		if err != nil {
			return err
		}
	}
	if err = f.directory.SyncCache(ctx); err != nil {
		return err
	}
	space := func(ctx context.Context, bytes uint64) error {
		observed, e := f.directory.Space(ctx)
		if e != nil {
			return e
		}
		if bytes > observed.AvailableBytes || observed.AvailableBytes-bytes < 1<<20 {
			return platform.ErrDiskSpace
		}
		return nil
	}
	stage = "Закрепление источника фильтра"
	var input *SearchInput
	if direct != nil && direct.draft != nil {
		input, err = OpenSearchRoot(ctx, o.pool, o.options.StatePath, *direct.draft, f.files[7])
	} else {
		_, snapshots, captureError := o.captureSearch(ctx, nativeSearchQuery{Scope: 1, CurrentDocument: state.ID})
		if captureError != nil {
			return captureError
		}
		snapshot := snapshots[state.ID]
		if snapshot.pin != nil {
			defer func() { failure = errors.Join(failure, snapshot.pin.Close()) }()
		}
		if snapshot.pin != nil {
			input, err = OpenSearchRoot(ctx, o.pool, o.options.StatePath, snapshot.root, f.files[7])
		} else {
			input, err = OpenSearchFile(ctx, o.pool, search.SearchTarget{Path: snapshot.path, Version: snapshot.root.Version}, state.RootID, &snapshot.format, f.files[7])
		}
	}
	if input != nil {
		defer func() {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			failure = errors.Join(failure, input.Close(cleanup))
		}()
	}
	if err != nil {
		return err
	}
	identity := view.VisibilityIdentity{FilterID: chain.ID, Generation: f.generation, RootID: chain.RootID, Revision: chain.Revision}
	// Все три masks получают свои generation; data/directory никогда не alias.
	coreWriter, err := view.NewVisibilityDraft(ctx, identity, f.files[0], f.files[1])
	if err != nil {
		return err
	}
	matchers := map[view.LinePredicate]*search.Matcher{}
	defer func() {
		for _, m := range matchers {
			m.Close()
		}
	}()
	match := func(ctx context.Context, line search.PreparedLine, p view.LinePredicate) (bool, error) {
		m := matchers[p]
		if m == nil {
			var e error
			m, e = search.NewMatcher(ctx, search.SearchRequest{Pattern: p.Pattern, CaseSensitive: p.CaseSensitive}, func(ctx context.Context, bytes uint64) (func(), error) {
				lease, e := o.admitSearchQuery(ctx, bytes)
				if e != nil {
					return nil, e
				}
				return lease.Release, nil
			})
			if e != nil {
				return false, e
			}
			matchers[p] = m
		}
		found := false
		e := m.ScanPrepared(ctx, line, func(search.Match) error { found = true; return errFilterHit })
		if errors.Is(e, errFilterHit) {
			e = nil
		}
		return found, e
	}
	journalOffset := uint64(0)
	save := func(ctx context.Context, cp view.FilterCheckpoint) error {
		data, e := view.EncodeFilterCheckpoint(cp)
		if e != nil {
			return e
		}
		if journalOffset > math.MaxInt64-uint64(len(data))-4 {
			return document.ErrOverflow
		}
		record := make([]byte, 4, len(data)+4)
		binary.LittleEndian.PutUint32(record, uint32(len(data)))
		record = append(record, data...)
		if e = space(ctx, uint64(len(record))); e != nil {
			return e
		}
		n, e := f.files[6].WriteAt(ctx, record, int64(journalOffset))
		if e != nil {
			return e
		}
		if n != len(record) {
			return io.ErrShortWrite
		}
		if e = f.files[6].Sync(ctx); e != nil {
			return e
		}
		journalOffset += uint64(n)
		// Кэш только ускоряет навигацию: при заполнении прореживается, а не запрещает
		// большую исходную область. Истинный checkpoint остаётся в журнале на диске.
		if len(f.anchors) == 2048 {
			for i := 0; i < 1024; i++ {
				f.anchors[i] = f.anchors[i*2]
			}
			f.anchors = f.anchors[:1024]
		}
		if cp.Source.ConfirmedRaw < input.Input.Bytes {
			f.anchors = append(f.anchors, cp.Source)
		}
		return nil
	}
	progress := func(p view.FilterProgress) error {
		select {
		case o.progress <- DesktopEvent{Kind: "FilterProgress", DocumentID: state.ID, Bytes: p.Bytes, SearchRows: p.Lines}:
		default:
		}
		return ctx.Err()
	}
	cursorLine, cursorStart := uint64(0), uint64(0)
	cursorRaw := uint64(0)
	if automatic && r.editor != nil && (direct == nil || direct.prepared == nil) {
		logical := r.editor.View.Snapshot()
		cursorRaw, err = r.editor.Root.StoredOffsetOf(ctx, logical.Cursor)
		if err != nil {
			return err
		}
		scan := input.Input.Scan
		input.Input.Scan = func(ctx context.Context, cp *search.Checkpoint, observe func(uint64, []byte) error, emit func(search.PreparedLine) error) error {
			return scan(ctx, cp, observe, func(line search.PreparedLine) error {
				if line.RawStart <= cursorRaw && (cursorRaw < line.NextRaw || cursorRaw == input.Input.Bytes && line.NextRaw == cursorRaw && line.EOL == "") {
					cursorLine, cursorStart = line.Number, line.RawStart
				}
				return emit(line)
			})
		}
	}
	job := view.FilterJob{Chain: chain, Input: input.Input, Core: coreWriter, Match: match, Save: save, Space: space, Progress: progress}
	stage = "Построение опорной маски"
	if action == qt.ExcludeAction {
		// EXCLUDE без ONLY означает frozen полный вид; core строится одним проходом.
		if previous == nil {
			built, e := job.Run(ctx, nil)
			if e != nil {
				return e
			}
			f.core = built.Core
		} else {
			f.core, err = cloneFilterMask(ctx, previous.core, coreWriter, space)
			if err != nil {
				return err
			}
			f.anchors = append(f.anchors, previous.anchors...)
		}
	} else if previous != nil && action == qt.ContextAction {
		f.core, err = cloneFilterMask(ctx, previous.core, coreWriter, space)
		if err != nil {
			return err
		}
		f.anchors = append(f.anchors, previous.anchors...)
	} else {
		built, e := job.Run(ctx, nil)
		if e != nil {
			return e
		}
		f.core = built.Core
	}
	stage = "Построение ручных исключений"
	if action == qt.ExcludeAction || previous != nil && previous.manual != nil || rebuild != nil && rebuild.old.manual != nil || direct != nil && direct.manual != nil {
		manualID := identity
		manualID.Generation++
		writer, e := view.NewVisibilityDraft(ctx, manualID, f.files[4], f.files[5])
		if e != nil {
			return e
		}
		if direct != nil && direct.manual != nil {
			f.manual, err = view.BuildManualVisibility(ctx, f.core.Stats().Lines, writer, space, direct.manual)
			if err != nil {
				return err
			}
		} else if action == qt.ExcludeAction {
			frozen := f.core
			var old *view.VisibilityStore
			if previous != nil {
				frozen = previous.visible
				old = previous.manual
			}
			manualJob := job
			manualJob.Core = writer
			manualJob.Save = save
			if direct != nil && len(direct.excludeRanges) > 0 {
				ranges := direct.excludeRanges
				manualJob.Match = func(ctx context.Context, line search.PreparedLine, _ view.LinePredicate) (bool, error) {
					index := sort.Search(len(ranges), func(i int) bool { return ranges[i].Last >= line.Number })
					return index < len(ranges) && ranges[index].First <= line.Number, ctx.Err()
				}
			} else if direct != nil && direct.excludeFirst > 0 {
				if direct.excludeAfter <= direct.excludeFirst || direct.excludeAfter > f.core.Stats().Lines+1 {
					return view.ErrFilterInvalid
				}
				manualJob.Match = func(ctx context.Context, line search.PreparedLine, _ view.LinePredicate) (bool, error) {
					return line.Number >= direct.excludeFirst && line.Number < direct.excludeAfter, ctx.Err()
				}
			}
			built, e := (view.FilterExclusionJob{Job: manualJob, Predicate: predicate, Visible: frozen, Previous: old}).Run(ctx, nil)
			if e != nil {
				return e
			}
			f.manual = built.Core
		} else if rebuild != nil && rebuild.old.manual != nil {
			if err = rebuild.old.openMasks(ctx, o.pool, o.options.StatePath); err != nil {
				return err
			}
			defer func() {
				cleanup, cancel := worker.Detached(ctx)
				defer cancel()
				failure = errors.Join(failure, rebuild.old.close(cleanup))
			}()
			if rebuild.mapping != nil {
				f.manual, err = view.BuildManualVisibility(ctx, f.core.Stats().Lines, writer, space, func(ctx context.Context, line uint64) (bool, error) {
					source, ok := rebuild.mapping.sourceOf(line)
					if rebuild.reverse {
						source, ok = rebuild.mapping.outputOf(line)
					}
					if !ok {
						return false, nil
					}
					return rebuild.old.manual.Contains(ctx, source)
				})
			} else {
				f.manual, err = view.RebaseManualVisibility(ctx, rebuild.old.manual, rebuild.first, rebuild.after, f.core.Stats().Lines, writer, space)
			}
			if err != nil {
				return err
			}
		} else {
			f.manual, err = cloneFilterMask(ctx, previous.manual, writer, space)
			if err != nil {
				return err
			}
		}
		chain, err = chain.Excluded(manualID)
		if err != nil {
			return err
		}
		f.chain = chain
	}
	stage = "Расширение контекста"
	visibleID := identity
	visibleID.Generation += 2
	writer, err := view.NewVisibilityWriter(ctx, visibleID, f.core.Stats().Lines, f.files[2], f.files[3])
	if err != nil {
		return err
	}
	f.visible, err = view.ApplyFilterVisibility(ctx, chain, f.core, f.manual, writer, space, progress)
	if err != nil {
		return err
	}
	f.chain, err = chain.Publish(visibleID.Generation)
	if err != nil {
		return err
	}
	if previous != nil {
		f.original = previous.original
		f.originalView = previous.originalView
		f.originalMode = previous.originalMode
	} else {
		copyRecord := *r
		f.original = &copyRecord
		f.originalMode = state.Mode
		f.originalView = r.source.View.Snapshot()
		if r.editor != nil {
			f.originalView = r.editor.View.Snapshot()
		}
	}
	if automatic && r.editor != nil && f.visible.Stats().Visible > 0 {
		if cursorLine == 0 && cursorRaw == input.Input.Bytes {
			cursorLine = f.visible.Stats().Lines
			cursorStart = cursorRaw
		}
		if cursorLine > 0 {
			visible, e := f.visible.Contains(ctx, cursorLine)
			if e != nil {
				return e
			}
			if visible {
				f.ordinal, e = f.visible.Rank(ctx, cursorLine)
				if e != nil {
					return e
				}
				f.keepSelection = true
				offset := cursorRaw - min(cursorRaw-cursorStart, uint64(32<<10))
				aligned, e := r.editor.positionBeforeBoundary(ctx, offset)
				if e != nil {
					return e
				}
				f.offset, e = r.editor.Root.StoredOffsetOf(ctx, aligned)
				if e != nil {
					return e
				}
			}
		}
	}
	if direct != nil && direct.prepared != nil {
		f.moves = nil
		if previous != nil {
			f.moves = previous.moves
		}
		*direct.prepared = f
		f.preparedMemory = memory
		memoryTransferred = true
		published = true
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		return f.close(cleanup)
	}
	stage = "Публикация проекции фильтра"
	if err = o.publishFilter(ctx, r, f, input.Input); err != nil {
		return err
	}
	if previous != nil {
		f.moves = previous.moves
	}
	if rebuild != nil {
		f.moves = rebuild.old.moves
		if rebuild.fresh {
			newAfter := rebuild.after
			oldTotal, newTotal := rebuild.old.core.Stats().Lines, f.core.Stats().Lines
			if newTotal >= oldTotal {
				newAfter += newTotal - oldTotal
			} else {
				newAfter -= oldTotal - newTotal
			}
			f.moves = &filterMove{from: rebuild.old.chain.RootID, to: chain.RootID, first: rebuild.first, after: rebuild.after, newAfter: newAfter, previous: f.moves}
		}
	}
	r.filter = f
	if f.keepSelection && r.editor != nil {
		if err = o.restoreSelection(ctx, r); err != nil {
			return err
		}
	}
	f.keepSelection = false
	r.filterPending = nil
	published = true
	cleanupMasks, cancelMasks := worker.Detached(ctx)
	err = f.close(cleanupMasks)
	cancelMasks()
	if err != nil {
		return err
	}
	stage = "Закрытие предыдущей маски"
	if previous != nil {
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		if err = previous.close(cleanup); err != nil {
			return err
		}
	}
	o.tryStyling(ctx, r, false)
	if r.editor == nil {
		return o.tabMetadata(ctx, r)
	}
	return o.tabState(ctx, r)
}

// errFilterHit — успешный ранний выход literal matcher после первого совпадения.
var errFilterHit = errors.New("filter predicate matched")

// cloneFilterMask переносит bitmap страницы в новый независимый owner без текста.
func cloneFilterMask(ctx context.Context, old *view.VisibilityStore, w *view.VisibilityWriter, space func(context.Context, uint64) error) (*view.VisibilityStore, error) {
	if old == nil {
		return nil, view.ErrFilterInvalid
	}
	for i := uint64(0); i < old.Stats().Pages; i++ {
		p, e := old.Page(ctx, i)
		if e != nil {
			return nil, e
		}
		p.Generation = w.Identity().Generation
		if e = space(ctx, uint64(len(p.Bits))+64); e != nil {
			return nil, e
		}
		if e = w.Append(ctx, p); e != nil {
			return nil, e
		}
	}
	return w.Commit(ctx)
}

// filterFailure содержит лишь фиксированное имя стадии; cause доступна errors.Is,
// но не копируется в статус/метрики вместе с возможными путями или текстом.
type filterFailure struct {
	stage string
	cause error
}

// Error возвращает безопасную причину отказа и стадию фильтрации.
func (e *filterFailure) Error() string {
	reason := "операция не завершена"
	var remote *worker.RemoteError
	var native *qt.Error
	if errors.As(e.cause, &remote) {
		reason = remote.Error()
	}
	if errors.As(e.cause, &native) {
		reason = native.Error()
	}
	switch {
	case errors.Is(e.cause, view.ErrVisibilityCorrupt):
		reason = "повреждена карта видимости"
	case errors.Is(e.cause, view.ErrFilterInvalid):
		reason = "неверные параметры фильтра"
	case errors.Is(e.cause, view.ErrFilterStale):
		reason = "версия фильтра устарела"
	case errors.Is(e.cause, document.ErrInvalid):
		reason = "неверные координаты документа"
	case errors.Is(e.cause, worker.ErrProtocol):
		reason = "нарушен контракт worker"
	case errors.Is(e.cause, worker.ErrStaleMemory):
		reason = "устарело измерение памяти"
	case errors.Is(e.cause, worker.ErrUnproven):
		reason = "ресурсный допуск не подтверждён"
	case errors.Is(e.cause, worker.ErrNoMemory):
		reason = "недостаточно подтверждённой памяти"
	case errors.Is(e.cause, platform.ErrDiskSpace):
		reason = "недостаточно места"
	}
	return e.stage + ": " + reason + "."
}

// Unwrap сохраняет типизированную причину для Cancel/recovery без её вывода.
func (e *filterFailure) Unwrap() error { return e.cause }

// openMasks переоткрывает готовые masks только на время действия в readonly
// worker. Bulk не удерживает fd между заданиями: два поколения не превышают
// контракт 16 capabilities, даже когда новый draft готовится рядом со старым.
func (f *desktopFilter) openMasks(ctx context.Context, pool *worker.Pool, path string) (failure error) {
	if f.directory != nil {
		return nil
	}
	directory, err := pool.OpenRootForRole(ctx, worker.ViewportRole, path, []worker.ResourceKey{{Generation: f.generation}})
	if err != nil {
		return err
	}
	f.directory = directory
	success := false
	defer func() {
		if !success {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			failure = errors.Join(failure, f.close(cleanup))
		}
	}()
	count := 4
	if f.manual != nil {
		count = 6
	}
	for i := 0; i < count; i++ {
		f.files[i], err = directory.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: f.generation}, platform.ReadOnly)
		if err != nil {
			return err
		}
	}
	f.core, err = view.OpenVisibility(ctx, f.core.Identity(), f.files[0], f.files[1], view.VisibilityCacheLimit)
	if err != nil {
		return err
	}
	f.visible, err = view.OpenVisibility(ctx, f.visible.Identity(), f.files[2], f.files[3], view.VisibilityCacheLimit)
	if err != nil {
		return err
	}
	if f.manual != nil {
		f.manual, err = view.OpenVisibility(ctx, f.manual.Identity(), f.files[4], f.files[5], view.VisibilityCacheLimit)
		if err != nil {
			return err
		}
	}
	success = true
	return nil
}
