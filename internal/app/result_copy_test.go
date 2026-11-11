package app

import (
	"bytes"
	"crypto/sha256"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// resultCopyStore создаёт набор результатов из одной строки payload на
// синтетических файлах editTestFile, без worker и native.
func resultCopyStore(t *testing.T, payload []byte) *result.Store {
	t.Helper()
	files := result.Backends{Metadata: &editTestFile{}, Payload: &editTestFile{}, Index: &editTestFile{}}
	store, err := result.Create(t.Context(), files, result.Identity{SetID: 1, Generation: 2, QuerySHA256: sha256.Sum256([]byte("copy"))})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := store.AppendBytes(t.Context(), payload)
	if err != nil {
		t.Fatal(err)
	}
	span := document.DocRange{Start: document.DocPosition{RootID: 3, PieceID: 1}, End: document.DocPosition{RootID: 3, PieceID: 1, Offset: 1}}
	w, err := store.StartRanges(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Append(t.Context(), result.MatchRange{Revision: 2, Range: span}); err != nil {
		t.Fatal(err)
	}
	ranges, err := w.Finish(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	row := result.ResultRow{SourceID: 1, SourceLine: 1, Version: search.SearchVersion{DocumentID: 4, RootID: 3, Revision: 2}, Range: span, PayloadRef: ref, MatchRangesRef: ranges}
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestResultsCopyMeasuresInvalidBytes проверяет проход измерения копирования
// результатов, выполняемый до ClipboardBegin: вывод измеряется полностью, в том
// числе с «€» у предела порции 64 КиБ и с недопустимыми байтами, которые
// копирование не отклоняют.
func TestResultsCopyMeasuresInvalidBytes(t *testing.T) {
	for i, payload := range [][]byte{
		[]byte("a€b"),
		append(bytes.Repeat([]byte("x"), 65535), "€"...),
		{0xff},
		{0xe2, 0x82},
		{0xed, 0xa0, 0x80},
	} {
		store := resultCopyStore(t, payload)
		boundary := store.Boundary()
		plan := result.ExportPlan{ExportID: 1, Store: store.Identity(), Boundary: boundary, Completeness: result.Completed, Selection: result.ExportSelection{All: true, Rows: boundary.Rows, SHA256: result.AllSelectionHash(boundary.Rows)}, Format: "text-v1", Encoding: document.UTF8, Destination: filepath.Join(t.TempDir(), "clipboard.txt")}
		length, err := measureResultsCopy(func(emit func([]byte) error) error {
			return store.StreamExport(t.Context(), plan, nil, nil, emit)
		})
		if want := uint64(len("1:1\t") + len(payload) + 1); err != nil || length != want {
			t.Fatal(i, length, err)
		}
	}
}
