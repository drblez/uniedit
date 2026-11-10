package view

import (
	"context"
	"errors"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// RawProjection описывает один диапазон piece. Контроллер root выбирает его и
// original line из действующей ревизии; неизвестный номер остаётся неизвестным.
type RawProjection struct {
	PieceID                                         document.PieceID
	FileStart, PieceOffset, Length                  uint64
	Encoding                                        document.Encoding
	OriginalLine                                    LineReference
	ContinuesBefore, ContinuesAfter, MoreAfterRange bool
}

// ReadProjection читает raw из заимствованного reader под ctx и строит
// ограниченную UTF-8 страницу по request, сохраняя raw координаты и CRLF.
// Необязательный progress получает число прочитанных raw байтов и может
// прервать операцию ошибкой. Возвращает готовую ViewportPage либо ошибку
// аргументов, codec, I/O, progress или отмены; ErrPageFull завершает страницу
// успешно с признаком продолжения. Reader не закрывается.
func ReadProjection(ctx context.Context, reader source.ReadAtBackend, request ViewportRequest, raw RawProjection, progress func(uint64) error) (ViewportPage, error) {
	if ctx == nil || reader == nil || raw.PieceID == 0 || request.Start.PieceID != raw.PieceID || request.Start.Offset != raw.PieceOffset || raw.FileStart > math.MaxInt64 || raw.Length > math.MaxInt64-raw.FileStart {
		return ViewportPage{}, document.ErrInvalid
	}
	if _, err := document.Add64(raw.PieceOffset, raw.Length); err != nil {
		return ViewportPage{}, err
	}
	builder, err := NewPageBuilder(request)
	if err != nil {
		return ViewportPage{}, err
	}
	decoder, err := source.NewPieceDecoder(raw.Encoding, raw.FileStart)
	if err != nil {
		return ViewportPage{}, err
	}
	var text []byte
	var start, end document.DocPosition
	line := raw.OriginalLine
	continues := raw.ContinuesBefore
	pendingCR := false
	flush := func(after bool) error {
		if len(text) == 0 {
			return nil
		}
		fragment := Fragment{Text: text, Range: document.DocRange{Start: start, End: end}, Encoding: raw.Encoding, OriginalLine: line, ContinuesBefore: continues, ContinuesAfter: after}
		if err := builder.Add(fragment); err != nil {
			return err
		}
		text = text[:0]
		continues = after
		return nil
	}
	advanceLine := func(position document.DocPosition) error {
		var err error
		line.Number, err = line.Number.Add(document.Count{Known: true, Value: 1})
		if err != nil {
			return err
		}
		line.Start = position
		continues = false
		return nil
	}
	emit := func(value source.DecodedRune) error {
		if pendingCR && value.Value != '\n' {
			if err := flush(false); err != nil {
				return err
			}
			if err := advanceLine(end); err != nil {
				return err
			}
			pendingCR = false
		}
		// Ширина и байты — проекции единицы: недопустимая единица выдаётся своими
		// байтами (1 или 3), а не U+FFFD.
		width := value.Len()
		available := min(uint64(request.FragmentBytes), uint64(builder.Remaining()))
		if uint64(len(text)+width) > available {
			if err := flush(true); err != nil {
				return err
			}
			available = min(uint64(request.FragmentBytes), uint64(builder.Remaining()))
		}
		if uint64(width) > available || len(builder.page.Fragments) == cap(builder.page.Fragments) {
			return ErrPageFull
		}
		rawStart := raw.PieceOffset + (value.RawStart - raw.FileStart)
		rawEnd := raw.PieceOffset + (value.RawEnd - raw.FileStart)
		if len(text) == 0 {
			start = document.DocPosition{RootID: request.RootID, PieceID: raw.PieceID, Offset: rawStart}
		}
		text = value.AppendUTF8(text)
		end = document.DocPosition{RootID: request.RootID, PieceID: raw.PieceID, Offset: rawEnd}
		if value.Value == '\n' {
			if err := flush(false); err != nil {
				return err
			}
			pendingCR = false
			return advanceLine(end)
		}
		pendingCR = value.Value == '\r'
		return nil
	}
	var buffer [64 << 10]byte
	processed := uint64(0)
	pageFull := false
	for processed < raw.Length {
		if err = ctx.Err(); err != nil {
			return ViewportPage{}, err
		}
		if builder.Remaining() < 4 || len(builder.page.Fragments) == cap(builder.page.Fragments) {
			pageFull = true
			break
		}
		size := min(uint64(len(buffer)), raw.Length-processed)
		n, readError := reader.ReadAt(ctx, buffer[:size], int64(raw.FileStart+processed))
		if readError != nil {
			return ViewportPage{}, readError
		}
		if uint64(n) != size {
			return ViewportPage{}, source.ErrStaleSource
		}
		err = decoder.Feed(ctx, buffer[:n], processed+size == raw.Length, emit)
		if errors.Is(err, ErrPageFull) {
			pageFull = true
			break
		}
		if err != nil {
			return ViewportPage{}, err
		}
		processed += size
		if progress != nil {
			if err = progress(processed); err != nil {
				return ViewportPage{}, err
			}
		}
	}
	if !pageFull {
		if err = flush(raw.ContinuesAfter); errors.Is(err, ErrPageFull) {
			pageFull = true
		} else if err != nil {
			return ViewportPage{}, err
		}
	}
	return builder.Finish(pageFull || raw.MoreAfterRange)
}
