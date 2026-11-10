package qt

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// TestResultsWireKeepsUint64AndRejectsBrokenBoundaries проверяет независимый
// layout oracle, большие номера, корректность UTF-8 spans и transport admission.
func TestResultsWireKeepsUint64AndRejectsBrokenBoundaries(t *testing.T) {
	state := ResultsState{ID: 3, Generation: 4, Sequence: 5, Rows: 1<<54 + 200, Matches: 1 << 55, Sources: 3, Completeness: 5, Actuality: 2, Title: "Неполный набор"}
	data, err := ResultsStatePayload(state)
	if err != nil || binary.LittleEndian.Uint64(data[24:]) != state.Rows || data[2] != 5 || data[3] != 2 {
		t.Fatal(data, err)
	}
	row := ResultsRow{Row: 1 << 54, SourceID: 1, Line: 1<<55 + 1, Matches: 1, Source: "/данные.log", Text: []byte("яERROR"), Highlights: []ResultsHighlight{{2, 7}}}
	data, err = ResultsPagePayload(state, row.Row, []ResultsRow{row})
	if err != nil || binary.LittleEndian.Uint64(data[32:]) != row.Row || binary.LittleEndian.Uint64(data[48+16:]) != row.Line {
		t.Fatal(data, err)
	}
	row.Highlights[0].Start = 1
	if _, err = ResultsPagePayload(state, row.Row, []ResultsRow{row}); err == nil {
		t.Fatal("граница внутри UTF-8 принята")
	}
	row.Highlights = nil
	row.Source = strings.Repeat("x", MaxPayloadBytes)
	if _, err = ResultsPagePayload(state, row.Row, []ResultsRow{row}); err == nil {
		t.Fatal("слишком большая transport порция принята")
	}
}

// TestResultsPageKeepsInvalidBytes проверяет, что страница результатов передаёт
// байты проекции без замены, принимает границы диапазонов рядом с недопустимыми
// байтами и отвергает границы внутри корректной последовательности.
func TestResultsPageKeepsInvalidBytes(t *testing.T) {
	state := ResultsState{ID: 3, Generation: 4, Sequence: 5, Rows: 1, Matches: 4, Completeness: 3, Actuality: 1, Title: "Поиск"}
	// Единицы: ff [0,1), € [1,4), e2 [4,5), 82 [5,6), ed [6,7), a0 [7,8), 80 [8,9).
	text := []byte("\xff€\xe2\x82\xed\xa0\x80")
	row := ResultsRow{SourceID: 1, Line: 1, Matches: 4, Source: "/bin.dat", Text: text, Highlights: []ResultsHighlight{{0, 1}, {1, 4}, {5, 6}, {7, 8}}}
	data, err := ResultsPagePayload(state, 0, []ResultsRow{row})
	if err != nil {
		t.Fatal(err)
	}
	offset := 48 + 48 + len(row.Source)
	if binary.LittleEndian.Uint32(data[48+32:]) != uint32(len(text)) || !bytes.Equal(data[offset:offset+len(text)], text) {
		t.Fatal(data)
	}
	for _, span := range []ResultsHighlight{{2, 4}, {1, 3}} {
		row.Highlights = []ResultsHighlight{span}
		if _, err = ResultsPagePayload(state, 0, []ResultsRow{row}); err == nil {
			t.Fatal("граница внутри корректной последовательности принята", span)
		}
	}
}

// TestResultsNeverAdvertiseSkippedAreaAsCompleted запрещает ложный Completed
// на transport границе, даже если coordinator ошибочно передаст такую metadata.
func TestResultsNeverAdvertiseSkippedAreaAsCompleted(t *testing.T) {
	s := ResultsState{ID: 1, Generation: 1, Sequence: 1, Completeness: 3, Actuality: 1, Title: "Поиск", Skips: 1}
	if _, err := ResultsStatePayload(s); err == nil {
		t.Fatal("skipped area advertised Completed")
	}
	s.Completeness = 5
	if _, err := ResultsStatePayload(s); err != nil {
		t.Fatal(err)
	}
}

// TestResultsRequestsFenceIdentityAndReleaseUnexpectedPayload проверяет page
// count, opaque set identity, native actions и освобождение malformed payload.
func TestResultsRequestsFenceIdentityAndReleaseUnexpectedPayload(t *testing.T) {
	event := Event{Kind: ResultsEvent, DocumentID: 1, Revision: 2, WindowGeneration: 3, Arg0: ResultsPageAction, Arg1: 1 << 54, RequestID: 128}
	request, err := DecodeResultsRequest(event)
	if err != nil || request.Count != 128 || request.First != 1<<54 {
		t.Fatal(request, err)
	}
	event.RequestID = 129
	if _, err = DecodeResultsRequest(event); err == nil {
		t.Fatal("count >128 принят")
	}
	event.Arg0, event.RequestID = ResultsNavigateAction, 1<<54
	request, err = DecodeResultsRequest(event)
	if err != nil || request.Match != 1<<54 || request.First != 1<<54 {
		t.Fatal(request, err)
	}
	event.Arg0 = ResultsRepeatAction
	if _, err = DecodeResultsRequest(event); err == nil {
		t.Fatal("match ordinal принят для Repeat")
	}
	payload, err := NewPayload([]byte("unexpected"))
	if err != nil {
		t.Fatal(err)
	}
	event.Payload = payload
	if _, err = DecodeResultsRequest(event); err == nil {
		t.Fatal("payload принят")
	}
	if _, err = ReadPayload(payload, 0, 1); err == nil {
		t.Fatal("owned payload не освобождён")
	}
}

// TestResultsSelectionOwnership проверяет порядок/uint64 IDs и освобождение
// owned selection payload при успешном и ошибочном decode.
func TestResultsSelectionOwnership(t *testing.T) {
	for _, ids := range [][]uint64{{0, 1 << 54}, {2, 1}, {1, 1}} {
		var data []byte
		for _, id := range ids {
			data = binary.LittleEndian.AppendUint64(data, id)
		}
		h, err := NewPayload(data)
		if err != nil {
			t.Fatal(err)
		}
		e := Event{Kind: ResultsEvent, DocumentID: 1, Revision: 2, WindowGeneration: 3, Arg0: ResultsExportSelectedAction, Payload: h}
		r, err := DecodeResultsRequest(e)
		if ids[0] == 0 {
			if err != nil || len(r.Selected) != 2 || r.Selected[1] != ids[1] {
				t.Fatal(r, err)
			}
		} else if err == nil {
			t.Fatal("неупорядоченный выбор принят")
		}
		if _, err = ReadPayload(h, 0, 1); err == nil {
			t.Fatal("selection payload не освобождён")
		}
	}
}

// TestResultsRangeHasNoWindowOrIntLimit сохраняет большие uint64 границы и
// отвергает wrap до доступа к диску; выбор не зависит от 4096 строк native окна.
func TestResultsRangeHasNoWindowOrIntLimit(t *testing.T) {
	e := Event{Kind: ResultsEvent, DocumentID: 1, Revision: 2, WindowGeneration: 3, Arg0: ResultsExportRangeAction, Arg1: 1 << 54, RequestID: 1 << 54}
	r, err := DecodeResultsRequest(e)
	if err != nil || r.First != 1<<54 || r.RangeCount != 1<<54 {
		t.Fatal(r, err)
	}
	e.Arg1 = ^uint64(0) - 2
	e.RequestID = 3
	if _, err = DecodeResultsRequest(e); err == nil {
		t.Fatal("range overflow accepted")
	}
}
