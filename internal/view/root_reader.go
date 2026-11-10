package view

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ReadRootProjection читает ограниченную страницу единственного immutable root.
// ctx управляет I/O/декодированием; request задаёт revision/generation, начало и
// бюджет страницы; root/resolver заимствуются до возврата. firstLine содержит
// исходный номер/начало строки либо явно неизвестный Count. Возвращает страницу
// с WindowMap и More, не полный текст. Ошибки Unicode/версии/хранилища не меняют root.
func ReadRootProjection(ctx context.Context, root *document.Root, resolver source.PieceResolver, request ViewportRequest, firstLine LineReference) (ViewportPage, error) {
	if ctx == nil || root == nil || resolver == nil || request.RootID != root.ID() {
		return ViewportPage{}, document.ErrInvalid
	}
	builder, err := NewPageBuilder(request)
	if err != nil {
		return ViewportPage{}, err
	}
	p, err := document.NewProvenance(root)
	if err != nil {
		return ViewportPage{}, err
	}
	whole, err := p.WholeRange(ctx)
	if err != nil {
		return ViewportPage{}, err
	}
	span := document.DocRange{Start: request.Start, End: whole.End}
	// text — только текущий fragment; page владеет своими копиями в общем бюджете.
	text := make([]byte, 0, request.FragmentBytes)
	var start, end document.DocPosition
	line := firstLine
	if !line.Number.Known {
		line.Number = document.Count{}
	}
	continues := request.Start != whole.Start && line.Start != request.Start
	pendingCR := false
	flush := func(after bool) error {
		if len(text) == 0 {
			return nil
		}
		piece, err := root.PieceAt(ctx, start)
		if err != nil {
			return err
		}
		fragment := Fragment{Text: text, Range: document.DocRange{Start: start, End: end}, Encoding: piece.Encoding, OriginalLine: line, ContinuesBefore: continues, ContinuesAfter: after}
		if err = builder.Add(fragment); err != nil {
			return err
		}
		text = text[:0]
		continues = after
		return nil
	}
	advance := func(position document.DocPosition) error {
		var err error
		line.Number, err = line.Number.Add(document.Count{Known: true, Value: 1})
		line.Start = position
		continues = false
		return err
	}
	err = source.ReadRootRunes(ctx, p, span, resolver, func(value source.RootRune) error {
		if pendingCR && value.Value != '\n' {
			if err := flush(false); err != nil {
				return err
			}
			if err := advance(end); err != nil {
				return err
			}
			pendingCR = false
		}
		if len(text) != 0 && value.Range.Start.PieceID != start.PieceID {
			if err := flush(true); err != nil {
				return err
			}
		}
		// Ширина и байты — проекции единицы: недопустимая единица выдаётся своими
		// байтами (1 или 3), а не U+FFFD.
		width := value.Len()
		if len(text)+width > int(min(request.FragmentBytes, builder.Remaining())) {
			if err := flush(true); err != nil {
				return err
			}
		}
		if uint32(width) > builder.Remaining() || len(builder.page.Fragments) == cap(builder.page.Fragments) {
			return ErrPageFull
		}
		if len(text) == 0 {
			start = value.Range.Start
		}
		text = value.AppendUTF8(text)
		end = value.Range.End
		if value.Value == '\n' {
			if err := flush(false); err != nil {
				return err
			}
			pendingCR = false
			return advance(end)
		}
		pendingCR = value.Value == '\r'
		return nil
	})
	more := errors.Is(err, ErrPageFull)
	if err != nil && !more {
		return ViewportPage{}, err
	}
	if err = flush(more); errors.Is(err, ErrPageFull) {
		more = true
	} else if err != nil {
		return ViewportPage{}, err
	}
	return builder.Finish(more)
}
