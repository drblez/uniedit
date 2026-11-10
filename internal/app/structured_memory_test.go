package app

import (
	"context"
	"errors"
	"testing"
)

// TestStructuredBudgetReusesAdmittedHighWater проверяет реальный admission до sublease.
func TestStructuredBudgetReusesAdmittedHighWater(t *testing.T) {
	var calls, live int
	b := &structuredBudget{admit: func(ctx context.Context, n uint64) (func(), error) {
		calls++
		live++
		return func() { live-- }, ctx.Err()
	}}
	for range 10000 {
		release, err := b.reserve(t.Context(), 4096)
		if err != nil {
			t.Fatal(err)
		}
		release()
		release()
	}
	if calls != 1 || live != 1 || b.current != 0 {
		t.Fatal(calls, live, b.current)
	}
	if err := b.close(); err != nil || live != 0 {
		t.Fatal(err, live)
	}
	denied := errors.New("denied")
	b = &structuredBudget{admit: func(context.Context, uint64) (func(), error) { return nil, denied }}
	if _, err := b.reserve(t.Context(), 1); !errors.Is(err, denied) || b.current != 0 {
		t.Fatal(err)
	}
}
