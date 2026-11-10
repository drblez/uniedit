package view

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestVisibleSelectionAllCodecs проверяет partial UTF-8/raw границы, mixed EOL,
// скрытый диапазон и version fence без усечения/включения невидимых строк.
func TestVisibleSelectionAllCodecs(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		input, _ := filterTestInput(t, encoding, "a\r\nERROR one\rhidden\nERROR two\n")
		mask, _, _ := visibilityFromOracle(t, []bool{false, true, false, true, false})
		var result bytes.Buffer
		err := StreamVisibleSelection(t.Context(), input, mask, 0, input.Bytes, func(p []byte) error { _, e := result.Write(p); return e })
		if err != nil || result.String() != "ERROR one\rERROR two\n" {
			t.Fatal(encoding, result.String(), err)
		}
		if err = ValidateVisibleEdit(t.Context(), input, mask, 0, input.Bytes); !errors.Is(err, ErrHiddenRange) {
			t.Fatal(encoding, err)
		}
		input.Version.Revision++
		if err = StreamVisibleSelection(t.Context(), input, mask, 0, input.Bytes, func([]byte) error { return nil }); !errors.Is(err, ErrFilterStale) {
			t.Fatal("stale", err)
		}
	}
}

// TestVisibleSelectionCarriesUnitAcrossChunks копирует длинную строку из scratch,
// где граница порций Stream разрезает символ UTF-8 и тройку UTF-16, выдаёт байты
// проекции недопустимой единицы и не принимает конец выделения внутри неё.
func TestVisibleSelectionCarriesUnitAcrossChunks(t *testing.T) {
	prefix := strings.Repeat("a", 64<<10-1)
	for _, fixture := range []struct {
		encoding document.Encoding
		text     string
	}{
		{document.UTF8, prefix + "€b"},
		{document.UTF8, prefix + "\xe2\x82"},
		{document.UTF16LE, prefix + "\xed\xa0\x80b"},
	} {
		input, _ := filterTestInput(t, fixture.encoding, fixture.text)
		mask, _, _ := visibilityFromOracle(t, []bool{true})
		var result bytes.Buffer
		err := StreamVisibleSelection(t.Context(), input, mask, 0, input.Bytes, func(p []byte) error {
			if len(p) > 64<<10 {
				t.Fatal("порция больше 64 КиБ", len(p))
			}
			_, e := result.Write(p)
			return e
		})
		if err != nil || result.String() != fixture.text {
			t.Fatal(fixture.encoding, result.Len(), err)
		}
	}
	input, _ := filterTestInput(t, document.UTF16LE, "a\xed\xa0\x80b")
	mask, _, _ := visibilityFromOracle(t, []bool{true})
	var result bytes.Buffer
	if err := StreamVisibleSelection(t.Context(), input, mask, 4, 6, func(p []byte) error { _, e := result.Write(p); return e }); err != nil || result.String() != "\xed\xa0\x80" {
		t.Fatalf("%x %v", result.Bytes(), err)
	}
	if err := StreamVisibleSelection(t.Context(), input, mask, 5, 8, func([]byte) error { return nil }); !errors.Is(err, document.ErrInvalid) {
		t.Fatal("конец внутри одиночного суррогата принят", err)
	}
}

// TestVisibleSelectionScalarClipping проверяет границы UTF-16 surrogate pair,
// отсутствие hidden строк на выходе и отмену до первого emit.
func TestVisibleSelectionScalarClipping(t *testing.T) {
	input, _ := filterTestInput(t, document.UTF16LE, "a🙂z\nhidden")
	mask, _, _ := visibilityFromOracle(t, []bool{true, false})
	var result bytes.Buffer
	err := StreamVisibleSelection(t.Context(), input, mask, 4, 8, func(p []byte) error { _, e := result.Write(p); return e })
	if err != nil || result.String() != "🙂" {
		t.Fatal(result.String(), err)
	}
	if err = StreamVisibleSelection(t.Context(), input, mask, 5, 8, func([]byte) error { return nil }); err == nil {
		t.Fatal("split surrogate accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = StreamVisibleSelection(ctx, input, mask, 2, input.Bytes, func([]byte) error { t.Fatal("emit after cancel"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
