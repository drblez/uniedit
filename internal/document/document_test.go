package document

import (
	"errors"
	"testing"
)

func editDocument(t *testing.T) *Document {
	t.Helper()
	doc, err := NewDocument(DocumentOptions{ID: 1, RootID: 2, HistoryID: 3,
		Mode: EditFull, Format: Format{Encoding: UTF8, InsertionEOL: LF}, Recovery: Protected})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestBufferModeDoesNotChangeTextHistoryOrRevision(t *testing.T) {
	doc := editDocument(t)
	before := doc.Snapshot()
	for _, mode := range []Mode{EditWindowed, Browse, EditFull} {
		if err := doc.SetMode(mode); err != nil {
			t.Fatal(err)
		}
		expected := before
		expected.Mode = mode
		if got := doc.Snapshot(); got != expected {
			t.Fatalf("смена буфера изменила документ: %+v", got)
		}
	}
}

func TestSaveOfEarlierRevisionDoesNotLoseDirtyState(t *testing.T) {
	doc := editDocument(t)
	first := doc.Snapshot()
	if err := doc.Apply(first.Revision, 4, first.Format); err != nil {
		t.Fatal(err)
	}
	if err := doc.MarkSaved(first); err != nil || !doc.Snapshot().Dirty {
		t.Fatalf("сохранение старой версии очистило dirty: %v", err)
	}
	current := doc.Snapshot()
	if err := doc.MarkSaved(current); err != nil || doc.Snapshot().Dirty {
		t.Fatalf("сохранение текущего root не отмечено: %v", err)
	}
	if err := doc.Apply(current.Revision, first.RootID, first.Format); err != nil || !doc.Snapshot().Dirty {
		t.Fatalf("undo не отражено в dirty: %v", err)
	}
	if err := doc.Apply(doc.Snapshot().Revision, current.RootID, current.Format); err != nil || doc.Snapshot().Dirty {
		t.Fatalf("возврат к сохранённому root: %v", err)
	}
}

func TestSaveAsAssociationRejectsLateSaveOfPreviousTarget(t *testing.T) {
	doc, err := NewDocument(DocumentOptions{ID: 1, RootID: 2, HistoryID: 3, SourceID: 1, Mode: EditFull, Format: Format{Encoding: UTF8, InsertionEOL: LF}, Recovery: Protected})
	if err != nil {
		t.Fatal(err)
	}
	first := doc.Snapshot()
	if err = doc.Apply(1, 4, first.Format); err != nil {
		t.Fatal(err)
	}
	laterOldTarget := doc.Snapshot()
	if err = doc.BindSavedSource(1, 2, first); err != nil {
		t.Fatal(err)
	}
	before := doc.Snapshot()
	if before.SourceID != 2 || !before.Dirty {
		t.Fatal(before)
	}
	if err = doc.MarkSaved(laterOldTarget); !errors.Is(err, ErrStale) || doc.Snapshot() != before {
		t.Fatal("late Save старого пути очистил dirty нового Save As", err)
	}
}

func TestReadOnlyAndStaleApplyDoNotMutateDocument(t *testing.T) {
	doc := editDocument(t)
	before := doc.Snapshot()
	if err := doc.Apply(before.Revision+1, 4, before.Format); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if doc.Snapshot() != before {
		t.Fatal("stale apply изменил метаданные")
	}
	if err := doc.SetMode(Browse); err != nil {
		t.Fatal(err)
	}
	before = doc.Snapshot()
	if err := doc.Apply(before.Revision, 4, before.Format); !errors.Is(err, ErrReadOnly) || doc.Snapshot() != before {
		t.Fatalf("read-only изменён: %v", err)
	}
}

func TestFormatChangeRequiresNewImmutableRoot(t *testing.T) {
	doc := editDocument(t)
	before := doc.Snapshot()
	next := Format{Encoding: UTF16LE, BOM: true, InsertionEOL: CRLF}
	if err := doc.Apply(before.Revision, before.RootID, next); !errors.Is(err, ErrInvalid) {
		t.Fatal("изменены свойства неизменяемого root")
	}
	if err := doc.Apply(before.Revision, 4, next); err != nil || !doc.Snapshot().Dirty {
		t.Fatalf("новый формат не отражён в состоянии: %v", err)
	}
	if err := (Format{Encoding: UTF16BE, InsertionEOL: LF}).Validate(); err == nil {
		t.Fatal("UTF-16 без обязательного BOM принят")
	}
}

func TestBrowseCannotEditBeforeAutonomousBase(t *testing.T) {
	doc, err := NewDocument(DocumentOptions{ID: 1, RootID: 2, Mode: Browse,
		Format: Format{Encoding: UTF8, InsertionEOL: LF}, Recovery: PreparingBase})
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.SetMode(EditFull); err == nil {
		t.Fatal("редактирование без автономной базы")
	}
	if err := doc.AdoptPreparedBase(1, 4, 3, EditWindowed); err != nil {
		t.Fatal(err)
	}
	state := doc.Snapshot()
	if state.Dirty || state.RootID != 4 || state.HistoryID != 3 || state.Recovery != Protected || state.Revision != 2 {
		t.Fatalf("автономная база не принята атомарно: %+v", state)
	}
}

func TestReadOnlyToggleDoesNotAllowReplacingExistingHistory(t *testing.T) {
	doc := editDocument(t)
	if err := doc.SetMode(Browse); err != nil {
		t.Fatal(err)
	}
	before := doc.Snapshot()
	if err := doc.AdoptPreparedBase(before.Revision, 4, 5, EditFull); !errors.Is(err, ErrInvalid) || doc.Snapshot() != before {
		t.Fatalf("можно заменить существующую историю при read-only: %v", err)
	}
}

// TestObserveSourceAdvancesOnlyUneditedBrowse проверяет, что внешнее наблюдение
// не превращается в пользовательскую правку и не обходит защиту Edit/history.
func TestObserveSourceAdvancesOnlyUneditedBrowse(t *testing.T) {
	doc, err := NewDocument(DocumentOptions{ID: 1, RootID: 1, SourceID: 1, Mode: Browse, Format: Format{Encoding: UTF8, InsertionEOL: LF}, Recovery: NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	if err = doc.ObserveSource(1, 2); err != nil {
		t.Fatal(err)
	}
	state := doc.Snapshot()
	if state.RootID != 2 || state.Revision != 2 || state.Dirty || state.HistoryID != 0 || state.SaveRevision != 2 {
		t.Fatal(state)
	}
	if err = doc.ObserveSource(1, 3); err != ErrStale {
		t.Fatal(err)
	}
	edit := editDocument(t)
	if err = edit.ObserveSource(edit.Snapshot().Revision, 99); err != ErrReadOnly {
		t.Fatal(err)
	}
}
