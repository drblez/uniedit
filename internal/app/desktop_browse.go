package app

import (
	"context"
	"encoding/binary"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// browsePage обслуживает ограниченный SourceRoot экран между порциями подготовки
// автономной базы. Тот же readonly input не меняет текущий offset (всё ReadAt).
func (o *desktopOwner) browsePage(ctx context.Context, r *desktopRecord, input *worker.RemoteFile, job desktopJob) (failure error) {
	if input == nil || job.view != r.handle || r.page == nil {
		return document.ErrStale
	}
	metadata, err := input.SourceMetadata(ctx)
	if err != nil {
		return err
	}
	if !observedBrowseSource(r.source.Source, metadata) {
		return source.ErrStaleSource
	}
	// Native знает visual rows, Go — глобальные raw позиции. На границе страницы
	// подгружаем соседний участок, сохраняя исходную каретку для повторного шага.
	var wrappedRetry *desktopJob
	if job.action == qt.NavigateAction && o.wrapped[r.source.Document.Snapshot().ID] {
		handled, reload, err := o.wrappedBrowseStep(ctx, r, job, r.fileNavigator(input))
		if err != nil || handled {
			return err
		}
		if reload != nil {
			copy := job
			wrappedRetry = &copy
			job.action, job.arg, job.position = qt.SeekAction, 0, reload
		}
	}
	state := r.source.Document.Snapshot()
	state.RootID = r.root
	state.Revision = document.Revision(r.revision)
	preamble, err := source.Preamble(state.Format)
	if err != nil {
		return err
	}
	if job.action == qt.NextPageAction && !r.page.More {
		return nil
	}
	size := r.source.Source.Version.Size - uint64(len(preamble))
	if r.source.ReadableBytes.Known {
		size = r.source.ReadableBytes.Value
	}
	offset := uint64(0)
	fragments := r.page.Fragments
	if len(fragments) > 0 {
		offset = fragments[0].Range.Start.Offset
		if job.action == qt.NextPageAction {
			offset = fragments[len(fragments)-1].Range.End.Offset
		} else {
			offset -= min(offset, 256<<10)
		}
	}
	offset = min(offset, size)
	nav := r.fileNavigator(input)
	if nav.Version.Size != size+uint64(len(preamble)) {
		nav.Version.Size = size + uint64(len(preamble))
		nav.Index = nil
	}
	current := r.source.View.Snapshot()
	previousGoal := r.verticalGoal
	published := false
	defer func() {
		if failure != nil && !published {
			_ = r.source.View.Apply(current.Revision, current)
			r.verticalGoal = previousGoal
		}
	}()
	start, knownLine, err := o.sourceNavigation(ctx, r, nav, current, job, offset, size)
	if err != nil {
		return err
	}
	offset = start.Offset
	req := view.ViewportRequest{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision, WindowGeneration: r.generation + 1, Start: start, PageBytes: 256 << 10, FragmentBytes: view.MaxFragmentBytes}
	page, err := view.ReadSourceAround(ctx, nav, req, start, 16<<10)
	// Опорная строка Locate задаёт номера всем следующим исходным строкам;
	// левый непроверенный контекст сохраняет честные неизвестные номера.
	if knownLine.Known {
		reference := view.LineReference{Number: knownLine, Start: start}
		found := false
		for i := range page.Fragments {
			fragment := &page.Fragments[i]
			if fragment.Range.Start == start {
				found = true
			}
			if !found {
				continue
			}
			fragment.OriginalLine = reference
			if !fragment.ContinuesAfter {
				reference.Start = fragment.Range.End
				next, addErr := document.Add64(reference.Number.Value, 1)
				if addErr != nil {
					reference.Number = document.Count{}
				} else if reference.Number.Known {
					reference.Number.Value = next
				}
			}
		}
	}
	if err != nil {
		return err
	}
	// Проверяем source после всех bytes и до видимой публикации. После Begin
	// короткий bounded native commit завершается даже при пользовательском Cancel:
	// draft не оставляет widget навсегда в Busy и прежний кадр не очищается.
	metadata, err = input.SourceMetadata(ctx)
	if err != nil {
		return err
	}
	if !observedBrowseSource(r.source.Source, metadata) {
		return source.ErrStaleSource
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// Собственного срока у публикации нет: каждый Call уже ограничен ожиданием
	// ACK. Более короткий срок превращает подтверждённую команду с поздним ACK
	// в context.DeadlineExceeded (на платформе windows SetSelection после новой
	// страницы Follow подтверждается через ~0,6 с), а срок, истёкший между
	// BeginPage и FinishPage, оставил бы вид в состоянии загрузки.
	ctx = context.WithoutCancel(ctx)
	request := o.request(r, qt.BeginPageCommand)
	request.WindowGeneration = req.WindowGeneration
	request.Arg0 = uint64(state.RootID)
	request.Arg1 = page.WindowMap.Length
	if _, err = o.client.Call(ctx, request, nil); err != nil {
		return err
	}
	r.generation = req.WindowGeneration
	if _, err = o.appendBrowseFragments(ctx, r, &page); err != nil {
		return err
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.FinishPageCommand), nil); err != nil {
		return err
	}
	published = true
	r.page = &page
	o.tryStyling(ctx, r, false)
	if err = o.restoreBrowseSelection(ctx, r); err != nil {
		return err
	}
	if err = o.tabMetadata(ctx, r); err != nil {
		return err
	}
	if wrappedRetry != nil {
		if _, _, err = o.wrappedBrowseStep(ctx, r, *wrappedRetry, nil); err != nil {
			return err
		}
	}
	select {
	case o.progress <- DesktopEvent{Kind: "Browsed", DocumentID: state.ID, Bytes: offset, Revision: state.Revision, Mode: document.Browse, ReadOnly: true, View: r.source.View.Snapshot()}:
	default:
	}
	return nil
}

// appendBrowseFragments упаковывает строки в ограниченные ABI пакеты. Один ACK
// подтверждает сразу страницу коротких строк; offset остаётся общим между пакетами.
func (o *desktopOwner) appendBrowseFragments(ctx context.Context, r *desktopRecord, page *view.ViewportPage) (uint64, error) {
	batch := make([]byte, 0, qt.MaxPayloadBytes)
	var offset uint64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, err := o.client.Call(ctx, o.request(r, qt.AppendFragmentsCommand), batch)
		batch = batch[:0]
		return err
	}
	for _, fragment := range page.Fragments {
		var line, flags uint64
		if fragment.OriginalLine.Number.Known {
			line = fragment.OriginalLine.Number.Value
		}
		if fragment.ContinuesBefore {
			flags |= 1
		}
		if fragment.ContinuesAfter {
			flags |= 2
		}
		if fragment.Synthetic {
			flags |= 4
		}
		data, err := qt.BrowseFragmentPayload(line, offset, flags, fragment.Text)
		if err != nil {
			return offset, err
		}
		if len(batch)+4+len(data) > qt.MaxPayloadBytes {
			if err = flush(); err != nil {
				return offset, err
			}
		}
		var length [4]byte
		binary.LittleEndian.PutUint32(length[:], uint32(len(data)))
		batch = append(batch, length[:]...)
		batch = append(batch, data...)
		offset += uint64(len(fragment.Text))
	}
	return offset, flush()
}
