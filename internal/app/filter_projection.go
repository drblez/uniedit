package app

import (
	"context"
	"encoding/binary"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// filterLineStart находит исходную строку от ближайшей known immutable опоры.
// Кэш необязателен; промах ведёт к bounded чтению, не к запрету большой области.
func filterLineStart(ctx context.Context, input search.JobInput, f *desktopFilter, line uint64) (document.DocPosition, error) {
	if line == 0 || line > f.visible.Stats().Lines {
		return document.DocPosition{}, errLineAbsent
	}
	var anchor *search.Checkpoint
	for i := range f.anchors {
		cp := &f.anchors[i]
		if cp.ConfirmedRows < line && (anchor == nil || cp.ConfirmedRows > anchor.ConfirmedRows) {
			anchor = cp
		}
	}
	if line == 1 {
		offset := uint64(0)
		if input.Version.Source != nil {
			p, e := source.Preamble(input.Format)
			if e != nil {
				return document.DocPosition{}, e
			}
			offset = uint64(len(p))
		}
		return input.Coordinates.Position(ctx, offset)
	}
	var found document.DocPosition
	var last search.PreparedLine
	err := input.Scan(ctx, anchor, nil, func(row search.PreparedLine) error {
		last = row
		if row.Number != line {
			return nil
		}
		p, e := input.Coordinates.Position(ctx, row.RawStart)
		if e != nil {
			return e
		}
		found = p
		return errLineLocated
	})
	if errors.Is(err, errLineLocated) {
		return found, nil
	}
	if err != nil {
		return found, err
	}
	if last.Number+1 == line && last.EOL != "" {
		return input.Coordinates.Position(ctx, input.Bytes)
	}
	return found, errLineAbsent
}

// filteredPage читает исходные фрагменты и пропускает hidden строки до native.
// Бюджет page/fragments ограничивает RAM, исходные line IDs остаются глобальными.
func (o *desktopOwner) filteredPage(ctx context.Context, r *desktopRecord, f *desktopFilter, input search.JobInput) (view.ViewportPage, error) {
	state := r.source.Document.Snapshot()
	first := document.DocPosition{RootID: state.RootID, PieceID: 1}
	if r.editor != nil {
		span, e := r.editor.WholeRange(ctx)
		if e != nil {
			return view.ViewportPage{}, e
		}
		first = span.Start
	}
	req := view.ViewportRequest{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision, WindowGeneration: r.generation + 1, Start: first, PageBytes: 256 << 10, FragmentBytes: view.MaxFragmentBytes}
	builder, err := view.NewPageBuilder(req)
	if err != nil {
		return view.ViewportPage{}, err
	}
	if f.visible.Stats().Visible == 0 {
		return builder.Finish(false)
	}
	ordinal := max(uint64(1), f.ordinal)
	line, err := f.visible.Select(ctx, ordinal)
	if err != nil {
		return view.ViewportPage{}, err
	}
	position, err := filterLineStart(ctx, input, f, line)
	if err != nil {
		return view.ViewportPage{}, err
	}
	originalStart := position
	if f.offset != 0 {
		position, err = input.Coordinates.Position(ctx, f.offset)
		if err != nil {
			return view.ViewportPage{}, err
		}
	}
	req.Start = position
	builder, err = view.NewPageBuilder(req)
	if err != nil {
		return view.ViewportPage{}, err
	}
	for ordinal <= f.visible.Stats().Visible {
		if err = ctx.Err(); err != nil {
			return view.ViewportPage{}, err
		}
		req.Start = position
		ref := view.LineReference{Number: document.Count{Known: true, Value: line}, Start: originalStart}
		var raw view.ViewportPage
		if r.editor != nil {
			raw, err = view.ReadRootProjection(ctx, r.editor.Root, r.editor.Resolver(), req, ref)
		} else {
			preamble, e := source.Preamble(input.Format)
			if e != nil {
				return view.ViewportPage{}, e
			}
			offset := uint64(len(preamble)) + position.Offset
			raw, err = view.ReadProjection(ctx, input.PrefixReader, req, view.RawProjection{PieceID: 1, FileStart: offset, PieceOffset: position.Offset, Length: input.Bytes - offset, Encoding: input.Format.Encoding, OriginalLine: ref}, nil)
		}
		if err != nil {
			return view.ViewportPage{}, err
		}
		if len(raw.Fragments) == 0 {
			return builder.Finish(false)
		}
		for _, fragment := range raw.Fragments {
			current := fragment.OriginalLine.Number.Value
			visible, e := f.visible.Contains(ctx, current)
			if e != nil {
				return view.ViewportPage{}, e
			}
			if visible {
				if e = builder.Add(fragment); errors.Is(e, view.ErrPageFull) {
					return builder.Finish(true)
				} else if e != nil {
					return view.ViewportPage{}, e
				}
				if !fragment.ContinuesAfter {
					ordinal++
					if ordinal > f.visible.Stats().Visible {
						return builder.Finish(false)
					}
				}
			}
			position = fragment.Range.End
			line = current
			if !fragment.ContinuesAfter {
				line++
				originalStart = position
			}
		}
		if !raw.More {
			return builder.Finish(false)
		}
		next, e := f.visible.Select(ctx, ordinal)
		if e != nil {
			return view.ViewportPage{}, e
		}
		// Длинная видимая строка продолжается с текущего fragment; большой скрытый
		// промежуток можно перепрыгнуть через опору вместо накопления hidden текста.
		if next > line {
			position, e = filterLineStart(ctx, input, f, next)
			if e != nil {
				return view.ViewportPage{}, e
			}
			line = next
			originalStart = position
		}
	}
	return builder.Finish(false)
}

// publishFilter готовит отдельный bounded native view. Исходный Full/Windowed
// buffer удерживается до RESET; ни одна промежуточная страница не видна.
func (o *desktopOwner) publishFilter(ctx context.Context, r *desktopRecord, f *desktopFilter, input search.JobInput) (failure error) {
	page, err := o.filteredPage(ctx, r, f, input)
	if err != nil {
		return err
	}
	if err = input.Verify(ctx); err != nil {
		return err
	}
	previous := *r
	created := r.filter == nil
	committed := false
	if created {
		kind := uint32(qt.CreateBrowseCommand)
		flags := uint32(0)
		if r.editor != nil {
			kind = qt.CreateEditorCommand
			flags = qt.WindowedProjection
		}
		req := qt.Request{Kind: kind, Flags: flags, DocumentID: uint64(page.DocumentID), ExpectedRevision: uint64(page.Revision), WindowGeneration: r.generation + 1, Arg0: uint64(f.chain.RootID), Arg1: uint64(r.handle)}
		ack, e := o.client.Call(ctx, req, nil)
		if ack.View == 0 {
			return errors.Join(e, ErrInvalid)
		}
		r.handle = ack.View
		r.seq = 0
		r.serial = 0
		r.generation = req.WindowGeneration
		r.revision = uint64(page.Revision)
		r.root = f.chain.RootID
		if e != nil {
			return e
		}
	}
	defer func() {
		if failure != nil && !committed {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			if created {
				_, e := o.client.Call(cleanup, o.request(r, qt.DisposeViewCommand), nil)
				failure = errors.Join(failure, e)
			}
			*r = previous
		}
	}()
	// Cancel до подготовки сохраняет прежний кадр; короткая native публикация
	// завершается независимо от отмены уже после всех файловых чтений.
	commit, cancel := worker.Detached(ctx)
	defer cancel()
	page.WindowGeneration = r.generation + 1
	page.WindowMap.Generation = page.WindowGeneration
	if r.editor == nil {
		req := o.request(r, qt.BeginPageCommand)
		req.WindowGeneration = page.WindowGeneration
		req.ExpectedRevision = uint64(f.chain.Revision)
		req.Arg0 = uint64(f.chain.RootID)
		req.Arg1 = page.WindowMap.Length
		if _, err = o.client.Call(commit, req, nil); err != nil {
			return err
		}
		r.generation = req.WindowGeneration
		r.revision = req.ExpectedRevision
		r.root = f.chain.RootID
		if _, err = o.appendBrowseFragments(commit, r, &page); err != nil {
			return err
		}
		if _, err = o.client.Call(commit, o.request(r, qt.FinishPageCommand), nil); err != nil {
			return err
		}
	} else {
		req := o.request(r, qt.BeginProjectionCommand)
		req.WindowGeneration = page.WindowGeneration
		req.ExpectedRevision = uint64(f.chain.Revision)
		req.Arg0 = uint64(f.chain.RootID)
		req.Arg1 = page.WindowMap.Length
		req.Flags = qt.WindowedProjection
		if _, err = o.client.Call(commit, req, nil); err != nil {
			return err
		}
		r.generation = req.WindowGeneration
		r.revision = req.ExpectedRevision
		r.root = f.chain.RootID
		text := make([]byte, 0, page.WindowMap.Length)
		for _, fragment := range page.Fragments {
			text = append(text, fragment.Text...)
		}
		for offset := 0; offset < len(text); {
			end := min(offset+qt.MaxPayloadBytes, len(text))
			req = o.request(r, qt.AppendProjectionCommand)
			req.Arg0 = uint64(offset)
			if _, err = o.client.Call(commit, req, text[offset:end]); err != nil {
				return err
			}
			offset = end
		}
		req = o.request(r, qt.FinishProjectionCommand)
		if _, err = o.client.Call(commit, req, nil); err != nil {
			return err
		}
	}
	if r.editor != nil {
		labels := make([]byte, 0, len(page.Fragments)*16)
		for i, fragment := range page.Fragments {
			if !fragment.OriginalLine.Number.Known {
				continue
			}
			var pair [16]byte
			binary.LittleEndian.PutUint64(pair[:], page.WindowMap.Segments[i].LocalStart)
			binary.LittleEndian.PutUint64(pair[8:], fragment.OriginalLine.Number.Value)
			labels = append(labels, pair[:]...)
		}
		if _, err = o.client.Call(commit, o.request(r, qt.LineLabelsCommand), labels); err != nil {
			return err
		}
	}
	r.page = &page
	r.full = false
	if created {
		req := o.request(r, qt.FilterSwapCommand)
		req.Arg0 = uint64(previous.handle)
		if _, err = o.client.Call(commit, req, nil); err != nil {
			return err
		}
	}
	committed = true
	if r.editor != nil {
		if err = r.editor.Document.SetMode(document.EditWindowed); err != nil {
			return err
		}
	}
	v := r.source.View.Snapshot()
	if r.editor != nil {
		v = r.editor.View.Snapshot()
	}
	v.FilterID = f.chain.ID
	if r.editor != nil {
		v.Projection = view.Windowed
	}
	v.Viewport = page.WindowMap.EmptyAnchor
	if len(page.Fragments) > 0 {
		v.Viewport = page.Fragments[0].Range.Start
	}
	if !f.keepSelection || len(page.Fragments) == 0 {
		v.Cursor = v.Viewport
		v.Selection = view.Selection{}
	}
	if r.editor != nil {
		err = r.editor.View.Apply(v.Revision, v)
	} else {
		err = r.source.View.Apply(v.Revision, v)
	}
	return err
}

// resetFilter возвращает сохранённый widget и точное логическое состояние.
// При stale root исходный native buffer обновляется из авторитетного Go root.
func (o *desktopOwner) resetFilter(ctx context.Context, r *desktopRecord) error {
	return o.resetFilterMoves(ctx, r, false)
}

// resetFilterKeepingMoves передаёт metadata chain в pending rebuild, не освобождая её.
func (o *desktopOwner) resetFilterKeepingMoves(ctx context.Context, r *desktopRecord) error {
	return o.resetFilterMoves(ctx, r, true)
}

// resetFilterMoves возвращает исходный widget; retain сохраняет mapping для rebuild.
func (o *desktopOwner) resetFilterMoves(ctx context.Context, r *desktopRecord, retain bool) error {
	f := r.filter
	if f == nil {
		return nil
	}
	// Перенос мог быть включён уже после фильтра. Сохранённый Full в таком
	// случае нельзя раскладывать целиком: сначала возвращаем его без soft wrap,
	// затем строим bounded окно и включаем layout на нём. Пустого кадра нет.
	boundedWrap := false
	if r.editor != nil && f.original.full && o.wrapped[r.source.Document.Snapshot().ID] {
		upper, err := r.editor.storedUpperUTF8()
		if err != nil {
			return err
		}
		boundedWrap = upper > 256<<10
	}
	if boundedWrap {
		if _, err := o.client.Call(ctx, o.request(r, qt.WrapCommand), nil); err != nil {
			return err
		}
	}
	req := o.request(r, qt.FilterRestoreCommand)
	req.Arg0 = uint64(f.original.handle)
	if _, err := o.client.Call(ctx, req, nil); err != nil {
		if boundedWrap {
			restore := o.request(r, qt.WrapCommand)
			restore.Arg0 = 1
			_, failure := o.client.Call(ctx, restore, nil)
			return errors.Join(err, failure)
		}
		return err
	}
	if !retain {
		releaseFilterMoves(f.moves)
		f.moves = nil
	}
	currentEditor := r.editor
	currentColumns := r.columns
	currentExternal := r.externalSeen
	*r = *f.original
	r.editor = currentEditor
	r.columns = currentColumns
	r.externalSeen = currentExternal
	r.filter = nil
	state := r.source.Document.Snapshot()
	if r.editor != nil {
		if state.Revision != f.originalView.Revision {
			v := r.editor.View.Snapshot()
			v.FilterID = 0
			if err := r.editor.View.Apply(v.Revision, v); err != nil {
				return err
			}
			if err := o.project(ctx, r); err != nil {
				return err
			}
		} else {
			if err := r.editor.Document.SetMode(f.originalMode); err != nil {
				return err
			}
			if err := r.editor.View.Apply(f.originalView.Revision, f.originalView); err != nil {
				return err
			}
		}
	} else {
		if err := r.source.View.Apply(f.originalView.Revision, f.originalView); err != nil {
			return err
		}
	}
	if boundedWrap {
		if err := o.project(ctx, r); err != nil {
			return err
		}
		restore := o.request(r, qt.WrapCommand)
		restore.Arg0 = 1
		if _, err := o.client.Call(ctx, restore, nil); err != nil {
			return err
		}
	}
	cleanup, cancel := worker.Detached(ctx)
	defer cancel()
	if err := f.close(cleanup); err != nil {
		return err
	}
	if r.editor == nil {
		return o.tabMetadata(ctx, r)
	}
	return o.tabState(ctx, r)
}
