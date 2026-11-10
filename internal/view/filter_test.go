package view

import (
	"context"
	"math"
	"strings"
	"testing"
)

// TestFilterChainIntersectionContextAndReset проверяет immutable metadata,
// порядок условий/контекста/исключений и полный RESET без ограничения N.
func TestFilterChainIntersectionContextAndReset(t *testing.T) {
	initial, err := NewFilterChain(3, 11, 2)
	if err != nil {
		t.Fatal(err)
	}
	first, err := initial.Only(LinePredicate{Pattern: "ERROR", CaseSensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	next, err := first.Only(LinePredicate{Pattern: "disk", CaseSensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	next, err = next.Context(math.MaxUint64)
	if err != nil {
		t.Fatal(err)
	}
	next, err = next.Excluded(VisibilityIdentity{FilterID: 3, Generation: 4, RootID: 11, Revision: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Predicates) != 1 || len(initial.Predicates) != 0 || next.ContextN != math.MaxUint64 || len(next.Predicates) != 2 {
		t.Fatal(initial, first, next)
	}
	original := first.Predicates[0]
	next.Predicates[0].Pattern = "changed"
	if first.Predicates[0] != original {
		t.Fatal("predicate alias")
	}
	ready, err := next.Publish(8)
	if err != nil || ready.State != FilterReady {
		t.Fatal(ready, err)
	}
	oldHash, err := next.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	readyHash, err := ready.Fingerprint()
	if err != nil || readyHash != oldHash {
		t.Fatal("state affected semantics", err)
	}
	stale, err := ready.MarkStale()
	if err != nil || stale.State != FilterStale || ready.State != FilterReady {
		t.Fatal(stale, err)
	}
	reset, err := stale.Reset()
	if err != nil || reset.RootID != initial.RootID || reset.Revision != initial.Revision || reset.State != FilterAll || len(reset.Predicates) != 0 || reset.ContextN != 0 || reset.ManualExcluded != (VisibilityIdentity{}) || reset.VisibilityGeneration != 0 {
		t.Fatal(reset, err)
	}
}

// TestFilterRejectsInvalidInputsWithoutPartialMutation отделяет stale mask от
// новой версии и проверяет естественное переполнение версии, не product cutoff.
func TestFilterRejectsInvalidInputsWithoutPartialMutation(t *testing.T) {
	chain, _ := NewFilterChain(3, 11, 2)
	if _, err := chain.Only(LinePredicate{Pattern: ""}); err == nil {
		t.Fatal("empty predicate")
	}
	if _, err := chain.Excluded(VisibilityIdentity{FilterID: 3, Generation: 1, RootID: 12, Revision: 2}); err != ErrFilterStale {
		t.Fatal(err)
	}
	chain.Version = math.MaxUint64
	if _, err := chain.Context(10001); err == nil {
		t.Fatal("wrapped version")
	}
	if chain.ContextN != 0 || len(chain.Predicates) != 0 || chain.State != FilterAll {
		t.Fatal("partial mutation")
	}
}

// TestOnlyMatchesOriginalRow проверяет AND до контекста, а не фильтрацию прежнего
// видимого фрагмента; краткая/скрытая проекция не участвует в predicate API.
func TestOnlyMatchesOriginalRow(t *testing.T) {
	chain, _ := NewFilterChain(3, 11, 2)
	chain, _ = chain.Only(LinePredicate{Pattern: "ERROR"})
	chain, _ = chain.Only(LinePredicate{Pattern: "disk"})
	for text, want := range map[string]bool{"ERROR disk": true, "ERROR network": false, "INFO disk": false} {
		got, err := chain.MatchLine(t.Context(), func(_ context.Context, p LinePredicate) (bool, error) { return strings.Contains(text, p.Pattern), nil })
		if err != nil || got != want {
			t.Fatal(text, got, want, err)
		}
	}
}
