//go:build integration

package qtprobe

import (
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

func TestGoTabStatePassesActualCABIWithoutLosingUint64Coordinates(t *testing.T) {
	gui := &guiView{root: 1, revision: 1, generation: 1}
	created := gui.call(t, qt.CreateEditorCommand, 1, 0, qt.FullProjection, nil)
	gui.id = created.View
	defer gui.call(t, qt.DisposeViewCommand, 0, 0, 0, nil)
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		state := qt.TabState{Title: "Документ & <имя>.txt", Format: document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.CRLF}, Mode: document.EditFull, ReadOnly: true, Line: document.Count{Known: true, Value: 1<<63 + 5}, Column: document.Count{Known: true, Value: 7}}
		data, err := state.Payload()
		if err != nil {
			t.Fatal(err)
		}
		capability, err := qt.ActionCapability(qt.CloseTabAction)
		if err != nil {
			t.Fatal(err)
		}
		gui.call(t, qt.SetTabStateCommand, capability, 0, 0, data)
	}
}
