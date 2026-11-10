package app

import (
	"crypto/sha256"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// TestSearchRunJournalKeepsPreviousRecordAfterTornWrite проверяет общий manifest:
// частичный новый слот не публикуется, а failed writer не повторяет запись вслепую.
func TestSearchRunJournalKeepsPreviousRecordAfterTornWrite(t *testing.T) {
	backend := &editTestFile{}
	journal, err := OpenSearchRunJournal(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	state := SearchRunState{Schema: 1, Identity: result.Identity{SetID: 1, Generation: 2, QuerySHA256: sha256.Sum256([]byte("scope"))}, Boundary: result.Boundary{MetadataBytes: 64, PayloadBytes: 64, IndexBytes: 64}, Ledger: result.LedgerBoundary{Bytes: 64, IndexBytes: 64}}
	if err = journal.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	next := state
	next.Completed = true
	backend.fail = true
	if err = journal.Save(t.Context(), next); err == nil {
		t.Fatal("ошибка потеряна")
	}
	backend.fail = false
	if err = journal.Save(t.Context(), next); err == nil {
		t.Fatal("неподтверждённый owner повторил Save")
	}
	journal, err = OpenSearchRunJournal(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	if actual, err := journal.Load(t.Context()); err != nil || actual.Completed {
		t.Fatal(actual, err)
	}
	if err = journal.Save(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	// Сохраняем только часть второго record после физического повреждения хвоста.
	backend.data = backend.data[:searchCheckpointSlotBytes+31]
	journal, err = OpenSearchRunJournal(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	if actual, err := journal.Load(t.Context()); err != nil || actual.Completed {
		t.Fatal(actual, err)
	}
	bad := state
	bad.Schema = 99
	if err = journal.Save(t.Context(), bad); !errors.Is(err, search.ErrCheckpointSchema) {
		t.Fatal(err)
	}
}
