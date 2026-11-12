package app

import (
	"bytes"
	"context"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// rebaseEditedPage готовит карту уже показанной UTF-8 правки Windowed без
// чтения raw stores и без замены Scintilla Document. Неподходящий codec,
// synthetic/invalid текст или переполнение bounded страницы дают nil: caller
// использует обычную сверку проекции. Ошибки чтения metadata возвращаются явно.
func (o *desktopOwner) rebaseEditedPage(ctx context.Context, r *desktopRecord, before *document.Root, edit *desktopEdit, after document.DocumentSnapshot) (*view.ViewportPage, error) {
	if r.page == nil || r.filter != nil || o.lineGutter || after.Format.Encoding != document.UTF8 ||
		uint64(len(edit.nativeText)) != edit.proposal.bytes || r.page.WindowMap.Length > 256<<10 {
		return nil, nil
	}
	old := r.page
	upper, err := r.editor.storedUpperUTF8()
	if err != nil {
		return nil, err
	}
	// После большого удаления документ может снова помещаться в Full.
	// Снимок governor уже получен при проекции: новый memory RPC здесь не нужен.
	if !o.wrapped[after.ID] || upper <= 256<<10 {
		peak, err := projectionPeak(upper, r.editor.Root.Stats().LineBreaks, true)
		if err == nil {
			if lease, reserveErr := o.governor.Reserve(ctx, worker.ViewportRole, worker.Editing, peak, time.Now()); reserveErr == nil {
				lease.Release()
				return nil, nil
			}
		}
	}
	span, err := old.Range(0, old.WindowMap.Length, document.Revision(r.revision), r.generation)
	if err != nil {
		return nil, nil
	}
	start, err := before.StoredOffsetOf(ctx, span.Start)
	if err != nil {
		return nil, err
	}
	text := make([]byte, 0, old.WindowMap.Length)
	for _, f := range old.Fragments {
		if f.Synthetic || f.Encoding != document.UTF8 {
			return nil, nil
		}
		text = append(text, f.Text...)
	}
	if edit.nativeStart > edit.nativeEnd || edit.nativeEnd > uint64(len(text)) {
		return nil, nil
	}
	length := uint64(len(text)) - (edit.nativeEnd - edit.nativeStart) + uint64(len(edit.nativeText))
	limit := uint64(256 << 10)
	if o.wrapped[after.ID] {
		limit = 64 << 10
	}
	if length > limit {
		return nil, nil
	}
	next := make([]byte, 0, length)
	next = append(next, text[:edit.nativeStart]...)
	next = append(next, edit.nativeText...)
	next = append(next, text[edit.nativeEnd:]...)
	if !utf8.Valid(next) {
		return nil, nil
	}
	root := r.editor.Root
	a, err := root.PositionAtStoredOffset(ctx, start)
	if err != nil {
		return nil, err
	}
	b, err := root.PositionAtStoredOffset(ctx, start+length)
	if err != nil {
		return nil, nil
	}
	builder, err := view.NewPageBuilder(view.ViewportRequest{DocumentID: after.ID, RootID: after.RootID, Revision: after.Revision, WindowGeneration: r.generation + 1, Start: a, PageBytes: 1 << 20, FragmentBytes: view.MaxFragmentBytes})
	if err != nil {
		return nil, err
	}
	provenance, err := document.NewProvenance(root)
	if err != nil {
		return nil, err
	}
	position := 0
	continues := len(old.Fragments) > 0 && old.Fragments[0].ContinuesBefore
	err = provenance.WalkRange(ctx, document.DocRange{Start: a, End: b}, func(raw document.RawRange) error {
		if raw.Piece.Encoding != document.UTF8 || raw.Piece.Length > uint64(len(next)-position) {
			return document.ErrInvalid
		}
		limit := position + int(raw.Piece.Length)
		from := raw.Range.Start
		for position < limit {
			count := min(limit-position, int(view.MaxFragmentBytes))
			for count > 0 && position+count < limit && !utf8.RuneStart(next[position+count]) {
				count--
			}
			if count == 0 {
				return document.ErrInvalid
			}
			part := next[position : position+count]
			if i := bytes.IndexAny(part, "\r\n"); i >= 0 {
				count = i + 1
				if part[i] == '\r' && count < len(part) && part[count] == '\n' {
					count++
				}
				part = part[:count]
			}
			if !utf8.Valid(part) {
				return document.ErrInvalid
			}
			to := from
			to.Offset += uint64(count)
			afterLine := part[len(part)-1] != '\r' && part[len(part)-1] != '\n'
			if err := builder.Add(view.Fragment{Text: part, Range: document.DocRange{Start: from, End: to}, Encoding: document.UTF8, ContinuesBefore: continues, ContinuesAfter: afterLine}); err != nil {
				return err
			}
			continues = afterLine
			from = to
			position += count
		}
		return nil
	})
	if err == view.ErrPageFull || err == document.ErrInvalid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if position != len(next) {
		return nil, nil
	}
	page, err := builder.Finish(start+length < root.Stats().StoredBytes)
	return &page, err
}
