package session

import (
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

func sessionDocumentFixture() SessionDocument {
	format := document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.CRLF}
	anchor := document.DocPosition{RootID: 3, PieceID: 1, Offset: 8}
	return SessionDocument{Document: document.DocumentSnapshot{ID: 1, RootID: 3, HistoryID: 1, Revision: 7, Mode: document.EditWindowed, Format: format, Dirty: true, SaveRevision: 2, Recovery: document.Protected}, Root: walTestRef(3), History: walTestRef(4), SavedRoot: walTestRef(1), SavedFormat: format, Catalogue: walTestRef(2), RecoveryGeneration: 1, WALID: 1, DurableSequence: 6, View: view.ViewState{ID: 1, DocumentID: 1, RootID: 3, Revision: 7, Mode: view.Edit, Projection: view.Windowed, Cursor: anchor, Viewport: anchor, Selection: view.Selection{Active: true, Range: document.DocRange{Start: anchor, End: anchor}}}}
}
func TestSessionDocumentFixedMetadataRoundTripAndVersionValidation(t *testing.T) {
	value := sessionDocumentFixture()
	data, err := EncodeSessionDocument(value)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeSessionDocument(data[:])
	if err != nil || got != value {
		t.Fatal(got, err)
	}
	for _, change := range []func(*SessionDocument){
		func(v *SessionDocument) { v.View.RootID++ }, func(v *SessionDocument) { v.Document.RootID++ },
		func(v *SessionDocument) { v.Document.Dirty = false }, func(v *SessionDocument) { v.Document.SourceID = 1 },
		func(v *SessionDocument) { v.View.Projection = view.Full }, func(v *SessionDocument) { v.History = document.PageRef{} },
	} {
		bad := value
		change(&bad)
		if _, err = EncodeSessionDocument(bad); err == nil {
			t.Fatal("несогласованный session item принят", bad)
		}
	}
	data[500] = 1
	if _, err = DecodeSessionDocument(data[:]); err == nil {
		t.Fatal("reserved bytes приняты")
	}
}
