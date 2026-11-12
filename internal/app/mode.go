package app

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopReproject применяет изменение RAM бюджета конфигурации без редактирования.
const desktopReproject uint64 = 1<<63 | 1

// projectionPeak оценивает дополнительные аллокации: gap buffer с запасом,
// styles, индексы строк и layout. Существующие буферы уже входят в измеренный RSS.
// При неизвестном числе строк принимается худший случай: каждый byte — перевод
// строки. Возврат из Windowed требует ещё 25% запаса, предотвращая дребезг режима.
func projectionPeak(bytes uint64, breaks document.Count, returning bool) (worker.PeakEstimate, error) {
	lines := bytes
	if breaks.Known {
		lines = breaks.Value
	}
	if lines == math.MaxUint64 {
		return worker.PeakEstimate{}, document.ErrOverflow
	}
	lines++
	if bytes > math.MaxUint64/48 || lines > math.MaxUint64/32 {
		return worker.PeakEstimate{}, document.ErrOverflow
	}
	// Layout включает копии chars/styles/positions Scintilla и временные Qt
	// UTF-16/glyph buffers для длинной строки; число строк само по себе их не ограничивает.
	layout, err := document.Add64(48*bytes, 32*lines)
	if err != nil {
		return worker.PeakEstimate{}, err
	}
	peak := worker.PeakEstimate{Known: true, NativeText: 3 * bytes, NativeStyles: bytes, LineIndexes: 24 * lines, Layout: layout, GoBuffers: 2 << 20, Queues: 2 << 20}
	n, err := peak.Bytes()
	if err != nil {
		return peak, err
	}
	if returning {
		peak.Snapshots = n / 4
	}
	_, err = peak.Bytes()
	return peak, err
}

// windowPeak задаёт верхнюю оценку одной страницы, mapping, Qt layout и IPC копий.
func windowPeak() worker.PeakEstimate {
	return worker.PeakEstimate{Known: true, NativeText: 1 << 20, NativeStyles: 512 << 10, LineIndexes: 1 << 20, Layout: 8 << 20, Decode: 256 << 10, GoBuffers: 2 << 20, Queues: 1 << 20}
}

// project строит проекцию той же модели. Каждая native команда ограничена порцией;
// ни смена вида, ни загрузка страницы не создают root или новую запись undo.
func (o *desktopOwner) project(ctx context.Context, r *desktopRecord) error {
	if r.filterPending != nil && r.editor != nil {
		state := r.editor.Document.Snapshot()
		r.filterPending.chain.RootID = state.RootID
		r.filterPending.chain.Revision = state.Revision
	}

	if r.filter != nil && r.editor != nil && (r.filter.chain.RootID != r.editor.Root.ID() || r.filter.chain.Revision != r.editor.Document.Snapshot().Revision) {
		return o.rebuildFilterAfterEdit(ctx, r)
	}
	return o.projectMode(ctx, r, false)
}

// projectMode допускает единственный безопасный fallback после изменения ресурса
// во время Full загрузки; повтор Full не зацикливается и root/history не меняются.
func (o *desktopOwner) projectMode(ctx context.Context, r *desktopRecord, forceWindow bool) error {
	e := r.editor
	if e == nil {
		return document.ErrInvalid
	}
	measurement, err := o.reserve(ctx, false)
	if err != nil {
		return err
	}
	measurement.Release()
	upper, err := e.storedUpperUTF8()
	if err != nil {
		return err
	}
	// Раскладка soft wrap одной огромной строки Scintilla не должна читать
	// весь root в GUI: крупный документ остаётся bounded Windowed-проекцией.
	forceWindow = forceWindow || o.wrapped[e.Document.Snapshot().ID] && upper > 256<<10
	full, err := projectionPeak(upper, e.Root.Stats().LineBreaks, !r.full)
	if err != nil {
		full.Known = false
	}
	choice, lease, err := o.governor.ChooseBuffer(ctx, worker.Editing, full, windowPeak(), time.Now())
	if forceWindow {
		if lease != nil {
			lease.Release()
		}
		choice = worker.WindowedBuffer
		lease, err = o.governor.Reserve(ctx, worker.ViewportRole, worker.Editing, windowPeak(), time.Now())
	}
	if err != nil {
		return err
	}
	defer func() {
		if lease != nil {
			lease.Release()
		}
	}()
	state := e.Document.Snapshot()
	v := e.View.Snapshot()
	length := uint64(0)
	var page *view.ViewportPage
	fullMode := choice == worker.FullBuffer
	if fullMode {
		length, err = e.UTF8Length(ctx)
	} else {
		pageBytes := uint32(256 << 10)
		if o.wrapped[state.ID] {
			// Wrap раскладывает всю resident строку. Экран с меньшим overscan
			// ограничивает стоимость layout длинного лога при наборе/смене вкладки;
			// размер логического файла и диапазоны действий не ограничиваются.
			pageBytes = 64 << 10
		}
		req := view.ViewportRequest{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision, WindowGeneration: r.generation + 1, Start: v.Viewport, PageBytes: pageBytes, FragmentBytes: view.MaxFragmentBytes}
		p, readErr := view.ReadRootAround(ctx, e.Root, e.Resolver(), req, req.Start, 16<<10)
		if readErr != nil {
			return readErr
		}
		if _, visible := pageLocal(&p, v.Cursor); !visible && !v.Selection.Active && !r.keepViewport {
			req.Start = v.Cursor
			p, readErr = view.ReadRootAround(ctx, e.Root, e.Resolver(), req, req.Start, 16<<10)
			if readErr != nil {
				return readErr
			}
			v.Viewport = v.Cursor
			if err = e.View.Apply(v.Revision, v); err != nil {
				return err
			}
		}
		page = &p
		length = p.WindowMap.Length
	}
	if err != nil {
		return err
	}
	if r.generation == math.MaxUint64 {
		return document.ErrOverflow
	}
	req := o.request(r, qt.BeginProjectionCommand)
	req.ExpectedRevision = uint64(state.Revision)
	req.WindowGeneration++
	req.Arg0 = uint64(state.RootID)
	req.Arg1 = length
	req.Flags = qt.WindowedProjection
	if fullMode {
		req.Flags = qt.FullProjection
	}
	ack, err := o.client.Call(ctx, req, nil)
	if ack.Status == qt.OK && ack.RequestID != 0 {
		r.revision = req.ExpectedRevision
		r.generation = req.WindowGeneration
		r.root = state.RootID
	}
	if err != nil {
		return err
	}
	var offset uint64
	sampled := time.Now()
	appendText := func(data []byte) error {
		if fullMode && time.Since(sampled) >= 150*time.Millisecond {
			// Выданный кредит не резервирует физическую RAM против других приложений.
			// Перед следующей порцией повторяем измерение; уже выделенная память входит
			// в RSS/Available, а новая оценка остаётся консервативной верхней границей.
			lease.Release()
			lease = nil
			measurement, readErr := o.reserve(ctx, false)
			if readErr != nil {
				return readErr
			}
			measurement.Release()
			lease, readErr = o.governor.Reserve(ctx, worker.BulkRole, worker.Editing, full, time.Now())
			if readErr != nil {
				return readErr
			}
			sampled = time.Now()
		}
		req := o.request(r, qt.AppendProjectionCommand)
		req.Arg0 = offset
		_, err := o.client.Call(ctx, req, data)
		if err == nil {
			offset += uint64(len(data))
		}
		return err
	}
	if fullMode {
		var span document.DocRange
		span, err = e.WholeRange(ctx)
		if err == nil {
			err = e.StreamUTF8(ctx, span, appendText)
		}
	} else {
		// WindowMap остаётся построчной, а Scintilla получает текст одним
		// ограниченным пакетом: сотни коротких строк больше не означают сотни ACK.
		batch := make([]byte, 0, length)
		for _, fragment := range page.Fragments {
			batch = append(batch, fragment.Text...)
		}
		if len(batch) > 0 {
			err = appendText(batch)
		}
	}
	if err != nil {
		if fullMode && (errors.Is(err, worker.ErrNoMemory) || errors.Is(err, worker.ErrStaleMemory) || errors.Is(err, worker.ErrUnproven)) {
			if lease != nil {
				lease.Release()
				lease = nil
			}
			return o.projectMode(ctx, r, true)
		}
		return err
	}
	next := *r
	next.full = fullMode
	next.page = page
	positions, stateErr := o.projectionState(ctx, &next)
	if stateErr != nil {
		return stateErr
	}
	finish := o.request(r, qt.FinishProjectionStateCommand)
	if !o.holdInput && !e.Document.IsReadOnly() && !session.ObserveProtection(e.Log.Snapshot(), time.Now()).BlockInput {
		finish.Arg0 = 1
	}
	if _, err = o.client.Call(ctx, finish, positions[:]); err != nil {
		return err
	}
	r.full = fullMode
	r.page = page
	projection, mode := view.Windowed, document.EditWindowed
	if fullMode {
		projection, mode = view.Full, document.EditFull
	}
	if err = e.Document.SetMode(mode); err != nil {
		return err
	}
	if err = e.View.SwitchProjection(state.Revision, projection); err != nil {
		return err
	}
	o.tryStyling(ctx, r, false)
	return nil
}

// utf8Offset считает decoded prefix порциями, когда обратный агрегат неизвестен.
func (e *Editor) utf8Offset(ctx context.Context, p document.DocPosition) (uint64, error) {
	if e.Root.Format().Encoding == document.UTF8 {
		return e.Root.StoredOffsetOf(ctx, p)
	}
	whole, err := e.WholeRange(ctx)
	if err != nil {
		return 0, err
	}
	var count uint64
	err = e.StreamUTF8(ctx, document.DocRange{Start: whole.Start, End: p}, func(data []byte) error {
		var err error
		count, err = document.Add64(count, uint64(len(data)))
		return err
	})
	return count, err
}

// localPosition переводит логическую границу; off-screen концы clamp сохраняются
// только в native, авторитетный диапазон выделения в View остаётся целым.
func (r *desktopRecord) localPosition(ctx context.Context, p document.DocPosition) (uint64, error) {
	if r.full {
		return r.editor.utf8Offset(ctx, p)
	}
	if r.page == nil {
		return 0, document.ErrStale
	}
	if local, ok := pageLocal(r.page, p); ok {
		return local, nil
	}
	raw, err := r.editor.Root.StoredOffsetOf(ctx, p)
	if err != nil {
		return 0, err
	}
	first, err := r.page.Position(0, document.Revision(r.revision), r.generation)
	if err != nil {
		return 0, err
	}
	start, err := r.editor.Root.StoredOffsetOf(ctx, first)
	if err != nil {
		return 0, err
	}
	if raw < start {
		return 0, nil
	}
	return r.page.WindowMap.Length, nil
}

// restoreSelection восстанавливает курсор, направление выделения и прокрутку.
func (o *desktopOwner) restoreSelection(ctx context.Context, r *desktopRecord) error {
	return o.restoreSelectionWithFlags(ctx, r, 0)
}

// restoreSelectionWithFlags добавляет только явно запрошенное раскрытие строк;
// обычное восстановление cursor/scroll сохраняет пользовательское сворачивание.
func (o *desktopOwner) restoreSelectionWithFlags(ctx context.Context, r *desktopRecord, flags uint32) error {
	state := r.editor.View.Snapshot()
	anchor, caret := state.Cursor, state.Cursor
	if state.Selection.Active {
		anchor = state.Selection.Range.Start
		if caret == anchor {
			anchor = state.Selection.Range.End
		}
	}
	a, err := r.localPosition(ctx, anchor)
	if err != nil {
		return err
	}
	b, err := r.localPosition(ctx, caret)
	if err != nil {
		return err
	}
	req := o.request(r, qt.SetSelectionCommand)
	req.Flags = flags
	req.Arg0 = a
	req.Arg1 = b
	if _, err = o.client.Call(ctx, req, nil); err != nil {
		return err
	}
	viewport, err := r.localPosition(ctx, state.Viewport)
	if err != nil {
		return err
	}
	req = o.request(r, qt.ScrollViewCommand)
	req.Arg0 = viewport
	req.Arg1 = r.xOffset
	_, err = o.client.Call(ctx, req, nil)
	return err
}

// navigate сохраняет глобальный anchor при Shift и выводит соседние страницы.
func (o *desktopOwner) navigate(ctx context.Context, r *desktopRecord, job desktopJob) error {
	state := r.editor.View.Snapshot()
	if !r.full {
		if _, visible := pageLocal(r.page, state.Cursor); !visible {
			state.Viewport = state.Cursor
			if err := r.editor.View.Apply(state.Revision, state); err != nil {
				return err
			}
			if err := o.project(ctx, r); err != nil {
				return err
			}
		}
	}
	key := uint32(job.arg)
	shift := job.arg&(uint64(1)<<32) != 0
	ctrl := job.arg&(uint64(1)<<33) != 0
	if job.action == qt.NextPageAction || job.action == qt.PreviousPageAction {
		key = 0x01000017
		if job.action == qt.PreviousPageAction {
			key = 0x01000016
		}
	}
	anchor := state.Cursor
	if state.Selection.Active {
		anchor = state.Selection.Range.Start
		if state.Cursor == anchor {
			anchor = state.Selection.Range.End
		}
	}
	var target document.DocPosition
	nativePositioned := false
	if ctrl && (key == 0x01000010 || key == 0x01000011) {
		whole, err := r.editor.WholeRange(ctx)
		if err != nil {
			return err
		}
		target = whole.Start
		if key == 0x01000011 {
			target = whole.End
		}
		state.Viewport = target
	} else {
		old, err := r.localPosition(ctx, state.Cursor)
		if err != nil {
			return err
		}
		req := o.request(r, qt.NavigateLocalCommand)
		req.Arg0 = uint64(key)
		if shift {
			req.Arg1 |= 1
		}
		if ctrl {
			req.Arg1 |= 2
		}
		ack, err := o.client.Call(ctx, req, nil)
		snap, decodeErr := qt.DecodeViewSnapshot(ack)
		if err = errors.Join(err, decodeErr); err != nil {
			return err
		}
		wrapped := ack.Arg1 != 0
		if wrapped && !r.full && snap.Caret == old {
			refreshed, err := o.reloadWrappedEditorEdge(ctx, r, key, old)
			if err != nil {
				return err
			}
			if refreshed {
				state = r.editor.View.Snapshot()
				retry := o.request(r, qt.NavigateLocalCommand)
				retry.Arg0, retry.Arg1 = req.Arg0, req.Arg1
				ack, err = o.client.Call(ctx, retry, nil)
				snap, decodeErr = qt.DecodeViewSnapshot(ack)
				if err = errors.Join(err, decodeErr); err != nil {
					return err
				}
			}
		}
		mapped, err := r.localRange(ctx, snap.Caret, snap.Caret)
		if err != nil {
			return err
		}
		target = mapped.Start
		nativePositioned = true
		viewport, mapErr := r.localRange(ctx, snap.Viewport, snap.Viewport)
		if mapErr != nil {
			return mapErr
		}
		state.Viewport = viewport.Start
		r.xOffset = snap.XOffset
		r.serial = snap.Serial
		if !r.full && !wrapped && (snap.Caret == old || key == 0x01000010 || key == 0x01000011) {
			nativePositioned = false
			if key == 0x01000010 || key == 0x01000011 || key == 0x01000013 || key == 0x01000015 || key == 0x01000016 || key == 0x01000017 {
				target, err = r.editor.lineMotion(ctx, state.Cursor, key)
				if err != nil {
					return err
				}
			} else {
				raw, err := r.editor.Root.StoredOffsetOf(ctx, state.Cursor)
				if err != nil {
					return err
				}
				backwards := key == 0x01000012 || key == 0x01000013 || key == 0x01000016
				step := uint64(1)
				if key == 0x01000016 || key == 0x01000017 {
					step = 64 << 10
				}
				if backwards {
					raw -= min(raw, step)
				} else {
					raw = min(r.editor.Root.Stats().StoredBytes, raw+step)
				}
				target, err = r.editor.positionBeforeBoundary(ctx, raw)
				if err != nil {
					return err
				}
				// Вперёд один raw byte может оказаться внутри UTF-16/UTF-8. Ищем следующую
				// строгую границу, не объявляя отдельный continuation byte символом.
				if !backwards && target == state.Cursor {
					for i := uint64(1); i <= 4 && raw+i <= r.editor.Root.Stats().StoredBytes; i++ {
						target, err = r.editor.positionBeforeBoundary(ctx, raw+i)
						if err != nil {
							return err
						}
						if target != state.Cursor {
							break
						}
					}
				}
			}
		}
	}
	state.Cursor = target
	state.Selection = view.Selection{}
	if shift && target != anchor {
		a, b := anchor, target
		aa, err := r.editor.Root.StoredOffsetOf(ctx, a)
		if err != nil {
			return err
		}
		bb, err := r.editor.Root.StoredOffsetOf(ctx, b)
		if err != nil {
			return err
		}
		if aa > bb {
			a, b = b, a
		}
		state.Selection = view.Selection{Active: true, Range: document.DocRange{Start: a, End: b}}
	}
	reproject := false
	if !r.full {
		if _, visible := pageLocal(r.page, target); !visible {
			state.Viewport = target
			reproject = true
		}
	}
	if err := r.editor.View.Apply(state.Revision, state); err != nil {
		return err
	}
	if reproject {
		return o.project(ctx, r)
	}
	// NavigateLocal уже установил ровно эти caret/selection/viewport. Повторные
	// SetSelection/Scroll добавляли два round-trip на каждую обычную клавишу.
	if nativePositioned {
		return nil
	}
	return o.restoreSelection(ctx, r)
}

// projectionState переводит логические позиции в подготовленную проекцию до
// её публикации. ABI применяет все четыре значения в одном GUI callback.
func (o *desktopOwner) projectionState(ctx context.Context, r *desktopRecord) (data [32]byte, failure error) {
	state := r.editor.View.Snapshot()
	anchor := state.Cursor
	if state.Selection.Active {
		anchor = state.Selection.Range.Start
		if anchor == state.Cursor {
			anchor = state.Selection.Range.End
		}
	}
	values := [4]uint64{0, 0, 0, r.xOffset}
	var err error
	for i, p := range []document.DocPosition{anchor, state.Cursor, state.Viewport} {
		values[i], err = r.localPosition(ctx, p)
		if err != nil {
			return data, err
		}
	}
	for i, value := range values {
		binary.LittleEndian.PutUint64(data[i*8:], value)
	}
	return data, nil
}
