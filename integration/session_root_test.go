//go:build integration

package integration_test

import (
	"context"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

func TestSessionRootChecksHistorySavepointAndRealUnicodePositions(t *testing.T) {
	ctx := context.Background()
	f := makeGenerationFixture(t)
	root := f.recovery.Root
	snapshot, err := f.g.Capture()
	if err != nil {
		t.Fatal(err)
	}
	h := f.recovery.History.Snapshot()
	cursor, err := root.PositionAtStoredOffset(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	end, err := root.PositionAtStoredOffset(ctx, root.Stats().StoredBytes)
	if err != nil {
		t.Fatal(err)
	}
	state := session.SessionDocument{Document: document.DocumentSnapshot{ID: 7, RootID: root.ID(), HistoryID: h.ID, Revision: h.Revision, Mode: document.EditWindowed, Format: root.Format(), Dirty: true, SaveRevision: 1, Recovery: document.Protected}, Root: root.Reference(), History: f.recovery.History.Reference(), Catalogue: f.recovery.Catalogue.Reference(), SavedRoot: snapshot.Heads().SavedRoot, SavedFormat: root.Format(), RecoveryGeneration: 1, WALID: 1, DurableSequence: h.DurableSeq, View: view.ViewState{ID: 1, DocumentID: 7, RootID: root.ID(), Revision: h.Revision, Mode: view.Edit, Projection: view.Windowed, Cursor: cursor, Viewport: cursor, Selection: view.Selection{Active: true, Range: document.DocRange{Start: cursor, End: end}}}}
	if err = session.ValidateSessionRoot(ctx, state, f.recovery.Pages, f.input.Open); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"unicode", "bounds", "sequence", "history-id", "catalogue", "saved-format"} {
		t.Run(scenario, func(t *testing.T) {
			bad := state
			switch scenario {
			case "unicode":
				position, err := root.PositionAtStoredOffset(ctx, 7)
				if err != nil {
					t.Fatal(err)
				}
				bad.View.Cursor = position
			case "bounds":
				bad.View.Viewport.Offset = ^uint64(0)
			case "sequence":
				bad.DurableSequence++
			case "history-id":
				bad.Document.HistoryID++
			case "catalogue":
				bad.Catalogue.Checksum[0] ^= 1
			case "saved-format":
				bad.SavedFormat.Encoding = document.CP1251
			}
			if err = session.ValidateSessionRoot(ctx, bad, f.recovery.Pages, f.input.Open); err == nil {
				t.Fatal("ошибочный session item принят")
			}
		})
	}
	// Реальная запись нового manifest и промежуточного файла на текущем хосте.
	src, dst, spool := newEditorPages(t), newEditorPages(t), newEditorPages(t)
	writer, err := session.CreateManifest(ctx, src, session.ManifestHeader{Generation: 1, Minor: 4})
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := session.EncodeSessionDocument(state)
	if err != nil {
		t.Fatal(err)
	}
	prefs, err := session.EncodeBufferPreferences(session.BufferPreferences{TabWidth: 4, IndentWidth: 4, Highlight: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.BeginDocument(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if err = writer.WriteFieldBytes(ctx, session.SessionStateField, fixed[:]); err != nil {
		t.Fatal(err)
	}
	if err = writer.WriteFieldBytes(ctx, session.SessionPreferencesField, prefs[:]); err != nil {
		t.Fatal(err)
	}
	if err = writer.CommitDocument(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := session.RewriteSession(ctx, src, dst, spool, 2, func(ctx context.Context, s session.SessionDocument, p session.BufferPreferences) error {
		return session.ValidateSessionRoot(ctx, s, f.recovery.Pages, f.input.Open)
	}, nil)
	if err != nil || result.Seal.Documents != 1 || result.Seal.Generation != 2 {
		t.Fatal(result, err)
	}
}
