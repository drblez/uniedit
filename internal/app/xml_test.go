package app

import (
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/structured"
)

// TestXMLFormatWholeRootSingleUndo проверяет все codecs, исходные сущности и CDATA.
func TestXMLFormatWholeRootSingleUndo(t *testing.T) {
	for _, codec := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		input := `<r  xmlns:n = "urn:n" a = 'x&amp;y'><n:x><![CDATA[x < y]]></n:x><!--keep--><?pi keep?></r>`
		e, _ := testEditor(t, codec, input)
		before := e.Document.Snapshot()
		if err := e.FormatXML(t.Context(), before.Revision, 1, structured.XMLOptions{Admit: replacementTestAdmission}); err != nil {
			t.Fatal(codec, err)
		}
		if editorText(t, e) != `<r xmlns:n="urn:n" a='x&amp;y'><n:x><![CDATA[x < y]]></n:x><!--keep--><?pi keep?></r>`+"\n" {
			t.Fatal("lossy XML", codec, editorText(t, e))
		}
		if e.Document.Snapshot().Revision != before.Revision+1 {
			t.Fatal("revision")
		}
		if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil {
			t.Fatal(err)
		}
		if editorText(t, e) != input {
			t.Fatal("undo", codec)
		}
	}
}

// TestXMLUnsafeAndReadOnlyKeepHistory проверяет отказ после записанного префикса.
func TestXMLUnsafeAndReadOnlyKeepHistory(t *testing.T) {
	for _, input := range []string{`<r  a = "1">text<b/>tail</r>`, `<r xml:space="preserve"> x </r>`, `<r xmlns:n="u"><n:x></r>`} {
		e, _ := testEditor(t, document.UTF8, input)
		before := e.Document.Snapshot()
		root := e.Root
		history := e.History.Snapshot()
		if err := e.FormatXML(t.Context(), before.Revision, 1, structured.XMLOptions{Admit: replacementTestAdmission}); err == nil {
			t.Fatal("accepted unsafe")
		}
		if e.Root != root || e.Document.Snapshot() != before || e.History.Snapshot() != history {
			t.Fatal("partial XML")
		}
	}
	e, _ := testEditor(t, document.UTF8, `<r/>`)
	if err := e.Document.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := e.ValidateXML(t.Context(), e.Document.Snapshot().Revision, structured.XMLOptions{Admit: replacementTestAdmission}); err != nil {
		t.Fatal(err)
	}
	if err := e.FormatXML(t.Context(), e.Document.Snapshot().Revision, 1, structured.XMLOptions{Admit: replacementTestAdmission}); !errors.Is(err, document.ErrReadOnly) {
		t.Fatal(err)
	}
}
