package app

import (
	"context"
	"encoding/binary"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"unicode/utf8"
)

// browsePage обслуживает ограниченный SourceRoot экран между порциями подготовки
// автономной базы. Тот же readonly input не меняет текущий offset (всё ReadAt).
func (o *desktopOwner) browsePage(ctx context.Context, r *desktopRecord, input *worker.RemoteFile, job desktopJob) error {
	if input == nil || job.view != r.handle || r.page == nil {
		return document.ErrStale
	}
	metadata, err := input.SourceMetadata(ctx)
	if err != nil {
		return err
	}
	if !observedSource(r.source.Source, metadata) {
		return source.ErrStaleSource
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
	// Кандидат предыдущей страницы выравнивается по строгой кодовой точке.
	// Это начало фрагмента, а не выдуманное начало логической строки.
	var prefix [4]byte
	count := min(uint64(len(prefix)), size-offset)
	if count > 0 {
		n, err := input.ReadAt(ctx, prefix[:count], int64(offset+uint64(len(preamble))))
		if err != nil {
			return err
		}
		if uint64(n) != count {
			return source.ErrStaleSource
		}
		if state.Format.Encoding == document.UTF8 {
			for offset < size && count > 0 && !utf8.RuneStart(prefix[0]) {
				offset++
				count--
				copy(prefix[:], prefix[1:])
			}
		}
		if state.Format.Encoding == document.UTF16LE || state.Format.Encoding == document.UTF16BE {
			offset -= offset % 2
			if count >= 2 {
				var value uint16
				if state.Format.Encoding == document.UTF16LE {
					value = binary.LittleEndian.Uint16(prefix[:2])
				} else {
					value = binary.BigEndian.Uint16(prefix[:2])
				}
				if value >= 0xdc00 && value <= 0xdfff {
					offset = min(size, offset+2)
				}
			}
		}
	}
	start := document.DocPosition{RootID: state.RootID, PieceID: 1, Offset: offset}
	req := view.ViewportRequest{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision, WindowGeneration: r.generation + 1, Start: start, PageBytes: 256 << 10, FragmentBytes: view.MaxFragmentBytes}
	line := view.LineReference{Start: start}
	if offset == 0 {
		line.Number = document.Count{Known: true, Value: 1}
	}
	page, err := view.ReadProjection(ctx, input, req, view.RawProjection{PieceID: 1, FileStart: uint64(len(preamble)) + offset, PieceOffset: offset, Length: size - offset, Encoding: state.Format.Encoding, OriginalLine: line, ContinuesBefore: offset != 0}, nil)
	if err != nil {
		return err
	}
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
	metadata, err = input.SourceMetadata(ctx)
	if err != nil {
		return err
	}
	if !observedSource(r.source.Source, metadata) {
		return source.ErrStaleSource
	}
	r.page = &page
	select {
	case o.progress <- DesktopEvent{Kind: "Browsed", DocumentID: state.ID, Bytes: offset}:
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
