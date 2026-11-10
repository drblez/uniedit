package app

import (
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestDirectBaseResultRangeUsesVerifiedRawCoordinates проверяет оптимизацию
// против общего mapper, BOM/UTF-16/legacy и отказ при ложной версии/границе.
func TestDirectBaseResultRangeUsesVerifiedRawCoordinates(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		prefix := "я "
		if encoding == document.CP1252 {
			prefix = "é "
		}
		e, _ := testEditor(t, encoding, prefix+"ERROR")
		want, err := e.MapUTF8Range(t.Context(), uint64(len(prefix)), uint64(len(prefix)+5))
		if err != nil {
			t.Fatal(err)
		}
		preamble, err := source.Preamble(e.Root.Format())
		if err != nil {
			t.Fatal(err)
		}
		hit := result.MatchRange{RawStart: document.Count{Known: true, Value: want.Start.Offset + uint64(len(preamble))}, RawEnd: document.Count{Known: true, Value: want.End.Offset + uint64(len(preamble))}}
		got, ok, err := directBaseResultRange(t.Context(), e, e.Expected, e.Root.Format(), hit)
		if err != nil || !ok || got != want {
			t.Fatal(encoding, got, want, ok, err)
		}
		changed := e.Expected
		changed.Identity.FileLow++
		if _, ok, err = directBaseResultRange(t.Context(), e, changed, e.Root.Format(), hit); err != nil || ok {
			t.Fatal(ok, err)
		}
		bad := hit
		bad.RawEnd.Value = e.Expected.Size + 1
		if _, _, err = directBaseResultRange(t.Context(), e, e.Expected, e.Root.Format(), bad); err == nil {
			t.Fatal("out of source")
		}
		if encoding == document.UTF8 || encoding == document.UTF16LE || encoding == document.UTF16BE {
			bad = hit
			bad.RawStart.Value = uint64(len(preamble)) + 1
			if _, _, err = directBaseResultRange(t.Context(), e, e.Expected, e.Root.Format(), bad); err == nil {
				t.Fatal("partial scalar")
			}
		}
		if err = e.Replace(t.Context(), e.Document.Snapshot().Revision, want, 9, func(emit func([]byte) error) error { return emit([]byte("other")) }); err != nil {
			t.Fatal(err)
		}
		if _, ok, err = directBaseResultRange(t.Context(), e, e.Expected, e.Root.Format(), hit); err != nil || ok {
			t.Fatal("dirty root direct-mapped", ok, err)
		}
	}
}

// TestResultNavigationPinsExactMixedRootAndRejectsChangedRevision проверяет
// actual reader/provenance: смешанные UTF-8/UTF-16 pieces не заменяются raw offset
// текущей кодировки. Поздняя версия не меняет cursor и прежние диапазоны.
func TestResultNavigationPinsExactMixedRootAndRejectsChangedRevision(t *testing.T) {
	e, _ := testEditor(t, document.UTF16BE, "яя ERROR")
	prefix, err := e.MapUTF8Range(t.Context(), 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Replace(t.Context(), e.Document.Snapshot().Revision, prefix, 3, func(emit func([]byte) error) error { return emit([]byte("🙂")) }); err != nil {
		t.Fatal(err)
	}
	span, err := e.MapUTF8Range(t.Context(), 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	state := e.Document.Snapshot()
	version := search.SearchVersion{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision}
	destination := resultDestination{source: result.SourceRecord{ID: 1, Target: search.SearchTarget{Version: version}, Format: state.Format}, match: result.MatchRange{Revision: state.Revision, Range: span}}
	r := &desktopRecord{source: &OpenedSource{Document: e.Document}, editor: e}
	o := desktopOwner{records: map[document.DocumentID]*desktopRecord{state.ID: r}}
	viewBefore := e.View.Snapshot()
	record, got, err := o.resultRecord(t.Context(), destination)
	if err != nil || record != r || got != span || e.View.Snapshot() != viewBefore {
		t.Fatal(record, got, err)
	}
	bad := destination
	bad.match.Range.End.Offset += 1000
	if _, _, err = o.resultRecord(t.Context(), bad); err == nil {
		t.Fatal("invalid range accepted")
	}
	if e.View.Snapshot() != viewBefore {
		t.Fatal("invalid navigation changed view")
	}
	if err = e.Replace(t.Context(), state.Revision, span, 4, func(emit func([]byte) error) error { return emit([]byte("other")) }); err != nil {
		t.Fatal(err)
	}
	viewBefore = e.View.Snapshot()
	if _, _, err = o.resultRecord(t.Context(), destination); !errors.Is(err, document.ErrStale) {
		t.Fatal(err)
	}
	if e.View.Snapshot() != viewBefore {
		t.Fatal("stale navigation changed view")
	}
	delete(o.records, state.ID)
	if _, _, err = o.resultRecord(t.Context(), destination); !errors.Is(err, document.ErrStale) {
		t.Fatal("closed document", err)
	}
}
