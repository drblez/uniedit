package command

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestHistorySessionNavigationAndClose проверяет draft, границы, длинные команды,
// владение ресурсами и отсутствие какого-либо persist API между сеансами.
func TestHistorySessionNavigationAndClose(t *testing.T) {
	held := 0
	h, err := NewHistory(func(context.Context, uint64) (func(), error) { held++; return func() { held-- }, nil })
	if err != nil {
		t.Fatal(err)
	}
	long := `FIND "` + strings.Repeat("я", 200000) + `"`
	for _, text := range []string{`COLS ON`, long, `RESET EXCLUDED`} {
		if err = h.Append(t.Context(), text); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{`RESET EXCLUDED`, long, `COLS ON`, `COLS ON`} {
		got, ok, err := h.Previous(t.Context(), "draft")
		if err != nil || !ok || got != want {
			t.Fatal(got, ok, err)
		}
	}
	for _, want := range []string{long, `RESET EXCLUDED`, "draft"} {
		got, ok, err := h.Next(t.Context())
		if err != nil || !ok || got != want {
			t.Fatal(got, ok, err)
		}
	}
	if _, ok, err := h.Next(t.Context()); err != nil || ok {
		t.Fatal(ok, err)
	}
	h.Close()
	if held != 0 {
		t.Fatal("leases leaked", held)
	}
	other, _ := NewHistory(commandTestAdmission)
	defer other.Close()
	if _, ok, err := other.Previous(t.Context(), "new"); err != nil || ok {
		t.Fatal("persisted history", ok, err)
	}
}

// TestHistoryAdmissionFailureLeavesPreviousEntries сохраняет уже введённое при
// отказе следующего append; ни count, ни прежний cursor/draft не подменяются.
func TestHistoryAdmissionFailureLeavesPreviousEntries(t *testing.T) {
	denied := errors.New("denied")
	reject := false
	h, _ := NewHistory(func(context.Context, uint64) (func(), error) {
		if reject {
			return nil, denied
		}
		return func() {}, nil
	})
	defer h.Close()
	if err := h.Append(t.Context(), "COLS"); err != nil {
		t.Fatal(err)
	}
	reject = true
	if err := h.Append(t.Context(), "ONLY \"secret\""); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	reject = false
	got, ok, err := h.Previous(t.Context(), "")
	if err != nil || !ok || got != "COLS" {
		t.Fatal(got, ok, err)
	}
}

// TestCompletionClosedNames не раскрывает queries и не предлагает shell имена.
func TestCompletionClosedNames(t *testing.T) {
	if got := Complete("re"); len(got) != 1 || got[0] != "RESET EXCLUDED" {
		t.Fatal(got)
	}
	if got := Complete("CON"); len(got) != 1 || got[0] != "CONTEXT" {
		t.Fatal(got)
	}
	if got := Complete("rm -rf"); len(got) != 0 {
		t.Fatal(got)
	}
}
