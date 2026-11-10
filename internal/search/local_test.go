package search

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// TestLocalStreamingBoundaries проверяет все границы UTF-8, Unicode fold и слово.
func TestLocalStreamingBoundaries(t *testing.T) {
	for _, tt := range []struct {
		text, pattern string
		cs, word      bool
		want          []Match
	}{
		{"🙂Яя🙂я", "я", false, false, []Match{{4, 6}, {6, 8}, {12, 14}}},
		{"я яя _я я!", "я", true, true, []Match{{0, 2}, {12, 14}}},
		{"ababa", "aba", true, false, []Match{{0, 3}, {2, 5}}},
		{"Σςσ", "σ", false, false, []Match{{0, 2}, {2, 4}, {4, 6}}},
		// Недопустимый байт не совпадает с U+FFFD образца и не входит в слово;
		// незавершённая последовательность в конце потока — такие же байты.
		{"\xff�\xed\xa0\x80�\xe2\x82", "�", true, false, []Match{{1, 4}, {7, 10}}},
		{"\xffя\xe2я\xe2\x82", "я", true, true, []Match{{1, 3}, {4, 6}}},
		{"a\x80b\xf0\x9f\x98", "b", true, false, []Match{{2, 3}}},
	} {
		for size := 1; size <= len(tt.text)+1; size++ {
			var got []Match
			err := Scan(context.Background(), func(emit func([]byte) error) error {
				for i := 0; i < len(tt.text); i += size {
					if err := emit([]byte(tt.text[i:min(i+size, len(tt.text))])); err != nil {
						return err
					}
				}
				return nil
			}, Request{Pattern: tt.pattern, CaseSensitive: tt.cs, WholeWord: tt.word}, func(m Match) error { got = append(got, m); return nil })
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatal(tt.text, size, got, tt.want, err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Scan(ctx, func(emit func([]byte) error) error { return emit([]byte("a")) }, Request{Pattern: "a"}, func(Match) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
