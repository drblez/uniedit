package app

import (
	"context"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestSearchOpenedScopeKeepsFrozenBufferVersions проверяет два документа,
// несохранённый второй буфер и изменение первого после фиксации области.
func TestSearchOpenedScopeKeepsFrozenBufferVersions(t *testing.T) {
	first, _ := testEditor(t, document.UTF8, "ERROR first")
	doc, err := document.NewDocument(document.DocumentOptions{ID: 2, RootID: 1, Mode: document.Browse, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	second, err := PrepareEditor(t.Context(), doc, nil, &editTestStorage{files: map[platform.ObjectName]*editTestFile{}}, EditorOptions{Generation: 2})
	if err != nil {
		t.Fatal(err)
	}
	span, err := second.WholeRange(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = second.Replace(t.Context(), second.Document.Snapshot().Revision, span, 1, func(send func([]byte) error) error { return send([]byte("ERROR second")) }); err != nil {
		t.Fatal(err)
	}
	editors := []*Editor{first, second}
	versions := make([]search.SearchVersion, 2)
	roots := make([]*document.Root, 2)
	resolvers := make([]source.PieceResolver, 2)
	for i, e := range editors {
		state := e.Document.Snapshot()
		versions[i] = search.SearchVersion{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision}
		roots[i], resolvers[i] = e.Root, e.Resolver()
	}
	request := search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: search.OpenedScope, Versions: versions}
	query, err := search.QueryHash(request, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		t.Fatal(err)
	}
	identity := result.Identity{SetID: 1, Generation: 1, QuerySHA256: query}
	store, err := result.Create(t.Context(), result.Backends{Metadata: &editTestFile{}, Payload: &editTestFile{}, Index: &editTestFile{}}, identity)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := result.CreateLedger(t.Context(), &editTestFile{}, &editTestFile{}, identity)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := OpenSearchRunJournal(t.Context(), &editTestFile{})
	if err != nil {
		t.Fatal(err)
	}
	scanner, err := NewSearchScanner(t.Context(), request, nil, nil, func(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.Close()
	// Изменяется текущий Editor, а сохранённый root старой версии остаётся immutable.
	span, err = first.WholeRange(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = first.Replace(t.Context(), first.Document.Snapshot().Revision, span, 1, func(send func([]byte) error) error { return send([]byte("changed without marker")) }); err != nil {
		t.Fatal(err)
	}
	before := first.Document.Snapshot()
	runner := SearchScopeRunner{Request: request, Store: store, Ledger: ledger, Journal: journal, Scanner: scanner, Open: func(ctx context.Context, target search.SearchTarget, _ uint64) (*SearchInput, error) {
		i := int(target.Version.DocumentID) - 1
		input, err := search.NewRootInput(target.Version, roots[i], resolvers[i], nil)
		return &SearchInput{Input: input}, err
	}}
	report, err := runner.Run(t.Context())
	if err != nil || report.Completeness != result.Completed || report.State.Boundary.Rows != 2 || report.State.Ledger.Sources != 2 {
		t.Fatal(report, err)
	}
	rows, err := store.ReadPage(t.Context(), 0, 10)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for i, row := range rows {
		text := ""
		if err := store.ReadPayload(t.Context(), row.PayloadRef, 0, row.PayloadRef.Length, func(data []byte) error { text += string(data); return nil }); err != nil {
			t.Fatal(err)
		}
		if text != []string{"ERROR first", "ERROR second"}[i] || row.Version != versions[i] {
			t.Fatal(i, text, row.Version)
		}
	}
	if first.Document.Snapshot() != before || !second.Document.Snapshot().Dirty {
		t.Fatal("поиск изменил буферы")
	}
}
