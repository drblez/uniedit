package view

import (
	"context"
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"io"
	"testing"
)

// virtualViewportFile генерирует требуемый диапазон без полноразмерного fixture.
// Размеры 64 МиБ/1/4 ГиБ/100 МиБ/1 ТиБ описывают источник, а не RAM allocation.
type virtualViewportFile struct {
	size, readBytes uint64
	calls, maxRead  int
	longLine        bool
}

// ReadAt выдаёт ASCII строки длиной 1024 либо одну длинную строку по offset.
func (r *virtualViewportFile) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 || uint64(offset) > r.size {
		return 0, io.EOF
	}
	r.calls++
	r.maxRead = max(r.maxRead, len(data))
	n := min(uint64(len(data)), r.size-uint64(offset))
	for i := uint64(0); i < n; i++ {
		data[i] = 'A'
		if !r.longLine && (uint64(offset)+i)%1024 == 1023 {
			data[i] = '\n'
		}
	}
	r.readBytes += n
	if n < uint64(len(data)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

// TestViewportLargeVirtualSourcesNeedNoCompleteIndex проверяет дальние uint64
// позиции и bounded чтение, в том числе за пределами всех контрольных fixtures.
func TestViewportLargeVirtualSourcesNeedNoCompleteIndex(t *testing.T) {
	for _, size := range []uint64{64 << 20, 1 << 30, 4 << 30, 100 << 20, 1 << 40} {
		for _, longLine := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/long=%t", size, longLine), func(t *testing.T) {
				reader := &virtualViewportFile{size: size, longLine: longLine}
				request := testRequest()
				request.Start.Offset = size - (1 << 20)
				request.FragmentBytes = 64
				// Неизвестный индекс не превращается в выдуманную строку 1.
				raw := RawProjection{PieceID: 1, FileStart: request.Start.Offset, PieceOffset: request.Start.Offset, Length: size - request.Start.Offset, Encoding: document.UTF8, ContinuesBefore: true}
				page, err := ReadProjection(t.Context(), reader, request, raw, nil)
				if err != nil || !page.More || page.Bytes > uint64(request.PageBytes) || reader.readBytes > 64<<10 || reader.maxRead > 64<<10 {
					t.Fatal(page.Bytes, page.More, reader, err)
				}
				for i, f := range page.Fragments {
					if f.OriginalLine.Number.Known || len(f.Text) > 64 {
						t.Fatal("invented line/full long text", f)
					}
					local := page.WindowMap.Segments[i].LocalStart
					position, err := page.Position(local, request.Revision, request.WindowGeneration)
					qtPosition, qtErr := page.PositionUTF16(i, 0, request.Revision, request.WindowGeneration)
					if err != nil || qtErr != nil || position != f.Range.Start || qtPosition != position || position.Offset < request.Start.Offset {
						t.Fatal(position, qtPosition, f.Range, err, qtErr)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				reader.calls = 0
				if _, err = ReadProjection(ctx, reader, request, raw, nil); !errors.Is(err, context.Canceled) || reader.calls != 0 {
					t.Fatal(reader.calls, err)
				}
			})
		}
	}
}

// TestSelectionSpansDifferentPiecesAndFragmentWindows сохраняет одну глобальную
// selection при смене физических окон и Full/Windowed; map разных поколений
// не смешивается, display-only переключение не меняет revision/root.
func TestSelectionSpansDifferentPiecesAndFragmentWindows(t *testing.T) {
	state := ViewState{ID: 1, DocumentID: 1, RootID: 7, Revision: 2, Mode: Edit, Projection: Full, Cursor: document.DocPosition{RootID: 7, PieceID: 2, Offset: 9}, Viewport: document.DocPosition{RootID: 7, PieceID: 1, Offset: 1}, Selection: Selection{Active: true, Range: document.DocRange{Start: document.DocPosition{RootID: 7, PieceID: 1, Offset: 1}, End: document.DocPosition{RootID: 7, PieceID: 2, Offset: 9}}}}
	v, err := New(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, piece := range []document.PieceID{1, 2} {
		request := testRequest()
		request.Start.PieceID = piece
		request.WindowGeneration = uint64(piece) + 10
		b, err := NewPageBuilder(request)
		if err != nil {
			t.Fatal(err)
		}
		f := fragment("A🙂я", document.UTF16BE, 0, 8)
		f.Range.Start.PieceID = piece
		f.Range.End.PieceID = piece
		f.OriginalLine.Start.PieceID = piece
		if err = b.Add(f); err != nil {
			t.Fatal(err)
		}
		page, err := b.Finish(true)
		if err != nil {
			t.Fatal(err)
		}
		got, err := page.PositionUTF16(0, 3, 2, request.WindowGeneration)
		if err != nil || got.PieceID != piece || got.Offset != 6 {
			t.Fatal(got, err)
		}
		if err = v.SwitchProjection(2, Windowed); err != nil {
			t.Fatal(err)
		}
		if err = v.SwitchProjection(2, Full); err != nil || v.Snapshot() != state {
			t.Fatal(v.Snapshot(), err)
		}
	}
}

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
		if _, err = page.Position(2, 2, 3); !errors.Is(err, source.ErrInvalidEncoding) {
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

// TestViewportProjectsInvalidUnits проверяет raw-ширину недопустимых единиц
// UTF-8, CP1251 и UTF-16 (тройки одиночного суррогата и нечётного байта) и
// отказ отображения позиции внутри единицы; inside отмечает такие позиции.
func TestViewportProjectsInvalidUnits(t *testing.T) {
	const inside = -1
	for _, entry := range []struct {
		encoding document.Encoding
		text     string
		raw      []int64
	}{
		{document.UTF8, "A\xff\x80€\xe2\x82", []int64{0, 1, 2, 3, inside, inside, 6, 7, 8}},
		{document.CP1251, "A\x98я", []int64{0, 1, 2, inside, 3}},
		{document.UTF16LE, "A\xed\xa0\x80\xe0\x81\x81", []int64{0, 2, inside, inside, 4, inside, inside, 5}},
	} {
		builder, err := NewPageBuilder(testRequest())
		if err != nil {
			t.Fatal(err)
		}
		if err = builder.Add(fragment(entry.text, entry.encoding, 100, uint64(entry.raw[len(entry.raw)-1]))); err != nil {
			t.Fatal(entry.encoding, err)
		}
		page, err := builder.Finish(false)
		if err != nil {
			t.Fatal(err)
		}
		for offset, want := range entry.raw {
			pos, err := page.Position(uint64(offset), 2, 3)
			if want == inside {
				if !errors.Is(err, source.ErrInvalidEncoding) {
					t.Fatal("позиция внутри единицы принята", entry.encoding, offset, pos, err)
				}
				continue
			}
			if err != nil || pos.Offset != 100+uint64(want) {
				t.Fatal(entry.encoding, offset, pos, err)
			}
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
