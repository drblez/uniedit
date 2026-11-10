package result

import (
	"bytes"
	"reflect"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// previewHit задаёт совпадение с колонкой column (шаги utf8.DecodeRune) и шириной width.
func previewHit(column, width uint64) MatchRange {
	return MatchRange{UTF8Start: document.Count{Known: true, Value: 100}, UTF8End: document.Count{Known: true, Value: 100 + width}, RunePosition: document.Count{Known: true, Value: column}}
}

// TestPreviewKeepsInvalidBytes проверяет, что превью передаёт недопустимые байты
// без замены на U+FFFD, а RunePosition отсчитывается шагами utf8.DecodeRune:
// каждый недопустимый байт, в том числе байт тройки ed a0 80, — одна позиция.
func TestPreviewKeepsInvalidBytes(t *testing.T) {
	payload := []byte("a\xffb\xe2\x82c\xed\xa0\x80d")
	store, rows := bytesStore(t, []bytesRow{{payload: payload, hits: []MatchRange{previewHit(1, 1), previewHit(5, 1), previewHit(6, 3), previewHit(9, 1)}}})
	preview, err := store.ReadPreview(t.Context(), rows[0])
	want := []PreviewHighlight{{1, 2}, {5, 6}, {6, 9}, {9, 10}}
	if err != nil || !bytes.Equal(preview.Text, payload) || preview.Truncated || !reflect.DeepEqual(preview.Highlights, want) {
		t.Fatalf("%q %v %v %v", preview.Text, preview.Truncated, preview.Highlights, err)
	}
}

// TestPreviewCutsAtUnitBoundary проверяет усечение по границе единицы проекции:
// корректная последовательность, разорванная пределом PreviewBytes, отрезается
// целиком, а недопустимые байты у предела и в конце строки сохраняются.
func TestPreviewCutsAtUnitBoundary(t *testing.T) {
	x := func(n int) []byte { return bytes.Repeat([]byte("x"), n) }
	cases := []struct {
		payload   []byte
		length    int
		truncated bool
	}{
		{append(x(510), "€tail"...), 510, true},
		{append(x(510), "\xe2\x82tail"...), 512, true},
		{append(x(511), "\xfftail"...), 512, true},
		{append(x(509), "\xed\xa0\x80tail"...), 512, true},
		{append(x(510), 0xe2, 0x82), 512, false},
	}
	for i, c := range cases {
		store, rows := bytesStore(t, []bytesRow{{payload: c.payload, hits: []MatchRange{previewHit(509, 1)}}})
		preview, err := store.ReadPreview(t.Context(), rows[0])
		if err != nil || !bytes.Equal(preview.Text, c.payload[:c.length]) || preview.Truncated != c.truncated {
			t.Fatal(i, len(preview.Text), preview.Truncated, err)
		}
		if !reflect.DeepEqual(preview.Highlights, []PreviewHighlight{{509, 510}}) {
			t.Fatal(i, preview.Highlights)
		}
	}
}
