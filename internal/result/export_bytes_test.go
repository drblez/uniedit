package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// bytesRow — payload одной строки и её совпадения для синтетического набора.
type bytesRow struct {
	payload []byte
	hits    []MatchRange
}

// bytesStore создаёт набор в памяти по образцу derived_test.go. Строки получают
// SourceID 1 и номера с 1; строка без hits получает одно совпадение без координат.
func bytesStore(t *testing.T, rows []bytesRow) (*Store, []ResultRow) {
	t.Helper()
	files := Backends{Metadata: &derivedMemory{}, Payload: &derivedMemory{}, Index: &derivedMemory{}}
	store, err := Create(t.Context(), files, Identity{SetID: 1, Generation: 2, QuerySHA256: sha256.Sum256([]byte("bytes"))})
	if err != nil {
		t.Fatal(err)
	}
	span := document.DocRange{Start: document.DocPosition{RootID: 3, PieceID: 1}, End: document.DocPosition{RootID: 3, PieceID: 1, Offset: 1}}
	out := make([]ResultRow, 0, len(rows))
	for i, r := range rows {
		ref, err := store.AppendBytes(t.Context(), r.payload)
		if err != nil {
			t.Fatal(err)
		}
		w, err := store.StartRanges(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		hits := r.hits
		if len(hits) == 0 {
			hits = []MatchRange{{}}
		}
		for _, hit := range hits {
			hit.Revision, hit.Range = 2, span
			if err = w.Append(t.Context(), hit); err != nil {
				t.Fatal(err)
			}
		}
		ranges, err := w.Finish(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		line := document.DocRange{Start: span.Start, End: document.DocPosition{RootID: 3, PieceID: 1, Offset: uint64(len(r.payload))}}
		out = append(out, ResultRow{SourceID: 1, SourceLine: uint64(i + 1), Version: search.SearchVersion{DocumentID: 4, RootID: 3, Revision: 2}, Range: line, PayloadRef: ref, MatchRangesRef: ranges})
	}
	if err = store.CommitBatch(t.Context(), out); err != nil {
		t.Fatal(err)
	}
	return store, out
}

// bytesPlan закрепляет весь подтверждённый набор store для формата format.
func bytesPlan(t *testing.T, store *Store, format string, completeness Completeness) ExportPlan {
	t.Helper()
	boundary := store.Boundary()
	plan := ExportPlan{ExportID: 1, Store: store.Identity(), Boundary: boundary, Completeness: completeness, Selection: ExportSelection{All: true, Rows: boundary.Rows, SHA256: AllSelectionHash(boundary.Rows)}, Format: format, Encoding: document.UTF8, Destination: filepath.Join(t.TempDir(), "results.txt")}
	if format == "file-text-v1" {
		plan.SourceLedger = LedgerBoundary{Bytes: headerBytes, IndexBytes: headerBytes + 32, Sources: 1}
	}
	return plan
}

// TestStreamExportWritesProjectionBytes проверяет правило экспорта: payload
// пишется байтами проекции без изменений, заголовок и префиксы строк не меняются.
func TestStreamExportWritesProjectionBytes(t *testing.T) {
	store, _ := bytesStore(t, []bytesRow{{payload: []byte{0xff}}, {payload: []byte{0xe2, 0x82}}, {payload: []byte{0xed, 0xa0, 0x80}}})
	name := func(context.Context, uint64) (string, error) { return "/данные/bin.dat", nil }
	cases := []struct {
		format       string
		completeness Completeness
		want         string
	}{
		{"text-v1", Completed, "1:1\t\xff\n1:2\t\xe2\x82\n1:3\t\xed\xa0\x80\n"},
		{"file-text-v1", Completed, "\"/данные/bin.dat\":1\t\xff\n\"/данные/bin.dat\":2\t\xe2\x82\n\"/данные/bin.dat\":3\t\xed\xa0\x80\n"},
		{"text-v1", Incomplete, incompleteExportHeader + "1:1\t\xff\n1:2\t\xe2\x82\n1:3\t\xed\xa0\x80\n"},
	}
	for _, c := range cases {
		var got []byte
		err := store.StreamExport(t.Context(), bytesPlan(t, store, c.format, c.completeness), nil, name, func(data []byte) error {
			got = append(got, data...)
			return nil
		})
		if err != nil || !bytes.Equal(got, []byte(c.want)) {
			t.Fatalf("%s/%s: %q %v", c.format, c.completeness, got, err)
		}
	}
}

// TestExportPayloadPartsEndAtUnitBoundaries проверяет разрез строки длиннее
// 64 КиБ с недопустимыми байтами: конкатенация порций равна payload, курсор после
// каждой порции стоит на границе единицы проекции UTF-8. В первой строке предел
// 64 КиБ попадает внутрь «€» и порция отступает к его началу; во второй — между
// недопустимыми байтами ed и a0, и порция не укорачивается.
func TestExportPayloadPartsEndAtUnitBoundaries(t *testing.T) {
	pattern := []byte("\xff\xe2\x82\xac\xed\xa0\x80a")
	payloads := [][]byte{
		append(append([]byte("bbbbbb"), bytes.Repeat(pattern, 20000)...), 0xe2, 0x82),
		append(append([]byte("bbb"), bytes.Repeat(pattern, 20000)...), 0xe2, 0x82),
	}
	store, _ := bytesStore(t, []bytesRow{{payload: payloads[0]}, {payload: payloads[1]}})
	text := &exportText{store: store, plan: bytesPlan(t, store, "text-v1", Completed)}
	got := make([][]byte, len(payloads))
	cuts := make([][]uint64, len(payloads))
	for cursor := (ExportCursor{Phase: "Header"}); cursor.Phase != "Done"; {
		data, next, err := text.nextPart(t.Context(), cursor)
		if err != nil {
			t.Fatal(err)
		}
		if cursor.Phase == "Payload" && cursor.Offset < uint64(len(payloads[cursor.Row])) {
			payload := payloads[cursor.Row]
			if len(data) == 0 || len(data) > 64<<10 || next.Phase != "Payload" || next.Row != cursor.Row || next.Offset != cursor.Offset+uint64(len(data)) || source.UnitBoundary(document.UTF8, payload, int(next.Offset)) != int(next.Offset) {
				t.Fatal(cursor, next, len(data))
			}
			got[cursor.Row] = append(got[cursor.Row], data...)
			cuts[cursor.Row] = append(cuts[cursor.Row], next.Offset)
		}
		cursor = next
	}
	for i, payload := range payloads {
		if !bytes.Equal(got[i], payload) {
			t.Fatal("конкатенация порций отличается от payload", i)
		}
	}
	if len(cuts[0]) != 3 || cuts[0][0] != 65535 || len(cuts[1]) != 3 || cuts[1][0] != 65536 {
		t.Fatal(cuts)
	}
}
