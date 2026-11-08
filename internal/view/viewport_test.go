package view

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"testing"
)

func testRequest() ViewportRequest {
	return ViewportRequest{DocumentID: 1, RootID: 7, Revision: 2, WindowGeneration: 3, Start: document.DocPosition{RootID: 7, PieceID: 1}, PageBytes: 4096, FragmentBytes: 64 << 10}
}
func fragment(text string, encoding document.Encoding, start, length uint64) Fragment {
	return Fragment{Text: []byte(text), Encoding: encoding, Range: document.DocRange{Start: document.DocPosition{RootID: 7, PieceID: 1, Offset: start}, End: document.DocPosition{RootID: 7, PieceID: 1, Offset: start + length}}, OriginalLine: LineReference{Number: document.Count{Known: true, Value: 17}, Start: document.DocPosition{RootID: 7, PieceID: 1}}}
}

func TestProjectionRetainsLogicalSelectionBeyondCurrentWindow(t *testing.T) {
	state := ViewState{ID: 1, DocumentID: 1, RootID: 7, Revision: 2, Mode: Edit, Projection: Full, Cursor: document.DocPosition{RootID: 7, PieceID: 20, Offset: 100}, Viewport: document.DocPosition{RootID: 7, PieceID: 20}, Selection: Selection{Active: true, Range: document.DocRange{Start: document.DocPosition{RootID: 7, PieceID: 1}, End: document.DocPosition{RootID: 7, PieceID: 999, Offset: 1}}}}
	view, err := New(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = view.SwitchProjection(2, Windowed); err != nil {
		t.Fatal(err)
	}
	if err = view.SwitchProjection(2, Full); err != nil {
		t.Fatal(err)
	}
	if view.Snapshot() != state {
		t.Fatal("логическое состояние потеряно", view.Snapshot())
	}
	if err = view.SwitchProjection(1, Windowed); !errors.Is(err, document.ErrStale) {
		t.Fatal("старая ревизия принята", err)
	}
}

func TestViewportMapsLegacyAndUTF16WithoutRawUTF8Assumption(t *testing.T) {
	for _, entry := range []struct {
		encoding                         document.Encoding
		text                             string
		rawLength, utf8Offset, rawOffset uint64
	}{
		{document.CP866, "AяB", 3, 3, 2}, {document.UTF16LE, "A🙂B", 8, 5, 6},
	} {
		builder, err := NewPageBuilder(testRequest())
		if err != nil {
			t.Fatal(err)
		}
		input := fragment(entry.text, entry.encoding, 100, entry.rawLength)
		if err = builder.Add(input); err != nil {
			t.Fatal(err)
		}
		input.Text[0] = 'X'
		page, err := builder.Finish(true)
		if err != nil {
			t.Fatal(err)
		}
		pos, err := page.Position(entry.utf8Offset, 2, 3)
		if err != nil || pos.Offset != 100+entry.rawOffset {
			t.Fatal(pos, err)
		}
		if page.Fragments[0].Text[0] != 'A' {
			t.Fatal("borrowed данные остались у вызывающего")
		}
		if _, err = page.Position(2, 2, 3); !errors.Is(err, document.ErrInvalid) {
			t.Fatal("середина UTF-8 символа принята", err)
		}
		if _, err = page.Position(0, 1, 3); !errors.Is(err, document.ErrStale) {
			t.Fatal(err)
		}
		if err = builder.Add(fragment("B", document.UTF8, 10, 1)); err == nil {
			t.Fatal("опубликованная страница изменена")
		}
	}
}

func TestQtUTF16RejectsHalfSurrogateAndSyntheticMap(t *testing.T) {
	b, _ := NewPageBuilder(testRequest())
	if err := b.Add(fragment("A🙂B", document.UTF16BE, 0, 8)); err != nil {
		t.Fatal(err)
	}
	p, err := b.Finish(false)
	if err != nil {
		t.Fatal(err)
	}
	if pos, err := p.PositionUTF16(0, 3, 2, 3); err != nil || pos.Offset != 6 {
		t.Fatal(pos, err)
	}
	if _, err = p.PositionUTF16(0, 2, 2, 3); !errors.Is(err, document.ErrInvalid) {
		t.Fatal("середина surrogate pair принята", err)
	}
	b, _ = NewPageBuilder(testRequest())
	if err = b.Add(Fragment{Text: []byte("…"), Synthetic: true}); err != nil {
		t.Fatal(err)
	}
	p, err = b.Finish(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Position(0, 2, 3); !errors.Is(err, document.ErrSynthetic) {
		t.Fatal(err)
	}
}

type endlessFragments struct {
	offset uint64
	calls  int
}

func (s *endlessFragments) Next(_ context.Context, limit uint32) (Fragment, bool, error) {
	s.calls++
	size := min(uint64(limit), uint64(16))
	f := fragment("AAAAAAAAAAAAAAAA"[:size], document.UTF8, s.offset, size)
	f.ContinuesBefore = s.offset != 0
	f.ContinuesAfter = true
	s.offset += size
	return f, true, nil
}
func TestViewportStopsAtWorkingBudgetWithoutPretendingEOF(t *testing.T) {
	source := &endlessFragments{}
	request := testRequest()
	page, err := BuildViewport(context.Background(), request, source)
	if err != nil {
		t.Fatal(err)
	}
	if page.Bytes > uint64(request.PageBytes) || !page.More || source.calls == 0 || source.calls > 16 {
		t.Fatal("страница не ограничена/усечена как полный документ", page.Bytes, page.More, source.calls)
	}
	for _, f := range page.Fragments {
		if f.OriginalLine.Number.Value != 17 || !f.ContinuesAfter {
			t.Fatal("фрагмент стал новой исходной строкой")
		}
	}
}
