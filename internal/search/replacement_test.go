package search

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestReplacementGroupsDollarAndAbsent проверяет независимый oracle расширения,
// включая group 0, число >9, optional/empty groups и отсутствие потери Unicode.
func TestReplacementGroupsDollarAndAbsent(t *testing.T) {
	names := []string{"", "word", "optional", "empty", "", "", "", "", "", "", "ten"}
	captures := make([]Capture, len(names))
	for i := range captures {
		captures[i] = Capture{-1, -1}
	}
	captures[0] = Capture{0, 5}
	captures[1] = Capture{0, 2}
	captures[3] = Capture{2, 2}
	captures[10] = Capture{2, 5}
	for _, trial := range []struct{ template, want string }{{"$1/${word}/$$/${optional}/${empty}/$10/$0", "я/я/$///abc/яabc"}, {"$1tail", "яtail"}, {"🙂", "🙂"}, {"", ""}} {
		t.Run(trial.template, func(t *testing.T) {
			held := uint64(0)
			p, err := NewReplacement(t.Context(), trial.template, names, func(ctx context.Context, n uint64) (func(), error) { held += n; return func() { held -= n }, ctx.Err() })
			if err != nil {
				t.Fatal(err)
			}
			var got strings.Builder
			text := []byte("яabc")
			err = p.Emit(t.Context(), captures, uint64(len(text)), func(b []byte) error { got.Write(b); return nil }, func(first, last uint64) error { got.Write(text[first:last]); return nil })
			if err != nil || got.String() != trial.want {
				t.Fatal(got.String(), trial.want, err)
			}
			p.Close()
			p.Close()
			if held != 0 {
				t.Fatal("credit leaked", held)
			}
		})
	}
}

// TestReplacementRejectsBeforeAnyEmission требует ошибку неизвестных групп и
// повреждённых captures до первого callback, без частичного результата/Commit.
func TestReplacementRejectsBeforeAnyEmission(t *testing.T) {
	admit := func(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() }
	for _, template := range []string{"$", "$x", "${missing}", "$2", "${", "${}", "$99999999999999999999999999", string([]byte{255})} {
		if p, err := NewReplacement(t.Context(), template, []string{"", "name"}, admit); p != nil || !errors.Is(err, ErrInvalid) {
			t.Fatal(template, p, err)
		}
	}
	p, err := NewReplacement(t.Context(), "prefix ${name}", []string{"", "name"}, admit)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	called := false
	literal := func([]byte) error { called = true; return nil }
	capture := func(uint64, uint64) error { called = true; return nil }
	for _, captures := range [][]Capture{{{0, 1}}, {{0, 1}, {-1, 0}}, {{0, 1}, {0, 4}}} {
		if err = p.Emit(t.Context(), captures, 1, literal, capture); !errors.Is(err, ErrInvalid) || called {
			t.Fatal("partial invalid expansion", called, err)
		}
	}
	if p, err := NewReplacement(t.Context(), "$1", []string{"", "name"}, func(context.Context, uint64) (func(), error) { return nil, ErrResource }); p != nil || !errors.Is(err, ErrResource) {
		t.Fatal(p, err)
	}
}

// TestReplacementLongLiteralUsesBoundedFullUTF8Chunks не ограничивает шаблон
// размером IPC; каждая выдача должна иметь полные UTF-8 codepoints.
func TestReplacementLongLiteralUsesBoundedFullUTF8Chunks(t *testing.T) {
	template := strings.Repeat("🙂я", 100000) + "$$"
	p, err := NewReplacement(t.Context(), template, []string{""}, func(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var got strings.Builder
	err = p.Emit(t.Context(), []Capture{{0, 0}}, 0, func(b []byte) error {
		if len(b) > 64<<10 || !utf8.Valid(b) {
			t.Fatal("oversized chunk")
		}
		got.Write(b)
		return nil
	}, func(uint64, uint64) error { return ErrInvalid })
	if err != nil || got.String() != strings.TrimSuffix(template, "$$")+"$" {
		t.Fatal("long expansion", got.Len(), err)
	}
}
