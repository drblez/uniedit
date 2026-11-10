package app

import (
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"io"
	"testing"
)

// TestLocateLineMixedRootAndEndings проверяет исходные номера после splice,
// CRLF/CR/LF, EOF и отсутствие мутации root/history при навигации.
func TestLocateLineMixedRootAndEndings(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		e, _ := testEditor(t, encoding, "a\r\nb\rc\n")
		span, err := e.MapUTF8Range(t.Context(), 3, 4)
		if err != nil {
			t.Fatal(err)
		}
		if err = e.Replace(t.Context(), e.Document.Snapshot().Revision, span, 9, func(emit func([]byte) error) error { return emit([]byte("xx\ny")) }); err != nil {
			t.Fatal(err)
		}
		// Independent UTF-8 oracle, including the empty trailing line.
		if text := editorText(t, e); text != "a\r\nxx\r\ny\rc\n" {
			t.Fatal(text)
		}
		before := e.Document.Snapshot()
		for line, offset := range []uint64{0, 3, 7, 9, 11} {
			got, err := e.locateLine(t.Context(), uint64(line+1))
			if err != nil {
				t.Fatal(encoding, line, err)
			}
			want, err := e.MapUTF8Range(t.Context(), offset, offset)
			actualRaw, actualErr := e.Root.StoredOffsetOf(t.Context(), got)
			expectedRaw, expectedErr := e.Root.StoredOffsetOf(t.Context(), want.Start)
			if err != nil || actualErr != nil || expectedErr != nil || actualRaw != expectedRaw {
				t.Fatal(encoding, line, got, want, err)
			}
		}
		if _, err = e.locateLine(t.Context(), 6); !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
		if e.Document.Snapshot() != before {
			t.Fatal("navigation mutated document")
		}
	}
}
