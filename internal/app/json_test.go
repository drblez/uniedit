package app

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/structured"
)

// TestJSONFormatWholeRootAndSingleUndo проверяет диск, codecs и одну транзакцию.
func TestJSONFormatWholeRootAndSingleUndo(t *testing.T) {
	for _, codec := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		e, _ := testEditor(t, codec, `{"x":123456789012345678901234567890,"x":[1,true]}`)
		before := e.Document.Snapshot()
		original := editorText(t, e)
		opts := structured.JSONOptions{Admit: replacementTestAdmission}
		if err := e.FormatJSON(t.Context(), before.Revision, 1, opts); err != nil {
			t.Fatal(codec, err)
		}
		if !strings.Contains(editorText(t, e), "\n  \"x\": 123456789012345678901234567890,") || e.Document.Snapshot().Revision != before.Revision+1 {
			t.Fatal("format", codec)
		}
		if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil {
			t.Fatal(err)
		}
		if editorText(t, e) != original {
			t.Fatal("undo", codec)
		}
	}
}

// TestJSONErrorsKeepRootHistory проверяет ошибку после уже записанного префикса.
func TestJSONErrorsKeepRootHistory(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, `{"valid":[1,2],"bad":}`)
	state := e.Document.Snapshot()
	root := e.Root
	history := e.History.Snapshot()
	err := e.FormatJSON(t.Context(), state.Revision, 1, structured.JSONOptions{Admit: replacementTestAdmission})
	var problem *structured.SyntaxError
	if !errors.As(err, &problem) || e.Root != root || e.Document.Snapshot() != state || e.History.Snapshot() != history {
		t.Fatal("partial change", err)
	}
}

// TestRootUTF8PullReaderMixedPieces проверяет pull чтение через границы mixed pieces.
func TestRootUTF8PullReaderMixedPieces(t *testing.T) {
	e, _ := testEditor(t, document.UTF16BE, "я🙂"+strings.Repeat("abc", 15000))
	input, err := source.NewRootUTF8Reader(t.Context(), e.Root, e.Resolver())
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	var part [7]byte
	for {
		n, err := input.Read(part[:])
		output.Write(part[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if output.String() != editorText(t, e) {
		t.Fatal("reader")
	}
}

// TestJSONReadOnlyAndResourceAbort не публикует уже подготовленный префикс.
func TestJSONReadOnlyAndResourceAbort(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, `{"a":[1,2]}`)
	before := e.Document.Snapshot()
	root := e.Root
	history := e.History.Snapshot()
	denied := errors.New("denied")
	if err := e.FormatJSON(t.Context(), before.Revision, 1, structured.JSONOptions{Admit: func(context.Context, uint64) (func(), error) { return nil, denied }}); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	if e.Root != root || e.Document.Snapshot() != before || e.History.Snapshot() != history {
		t.Fatal("resource partial commit")
	}
	if err := e.Document.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := e.ValidateJSON(t.Context(), before.Revision, structured.JSONOptions{Admit: replacementTestAdmission}); err != nil {
		t.Fatal(err)
	}
	if err := e.FormatJSON(t.Context(), before.Revision, 1, structured.JSONOptions{Admit: replacementTestAdmission}); !errors.Is(err, document.ErrReadOnly) {
		t.Fatal(err)
	}
}
