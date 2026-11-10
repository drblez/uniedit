package view

import (
	"context"
	"errors"
	"testing"
)

// TestManualVisibilityRebase сохраняет old excluded IDs по обе стороны правки,
// новые строки видимы; попытка перенести исключение внутри changed отклоняется.
func TestManualVisibilityRebase(t *testing.T) {
	for _, trial := range []struct {
		total uint64
		want  []bool
	}{{8, []bool{true, false, false, false, false, false, true, false}}, {5, []bool{true, false, false, true, false}}} {
		old, _, _ := visibilityFromOracle(t, []bool{true, false, false, false, true, false})
		id := old.Identity()
		id.Generation++
		id.RootID++
		writer, err := NewVisibilityWriter(t.Context(), id, trial.total, &visibilityMemoryFile{}, &visibilityMemoryFile{})
		if err != nil {
			t.Fatal(err)
		}
		result, err := RebaseManualVisibility(t.Context(), old, 2, 4, trial.total, writer, func(context.Context, uint64) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range trial.want {
			got, e := result.Contains(t.Context(), uint64(i+1))
			if e != nil || got != want {
				t.Fatal(trial.total, i, got, want, e)
			}
		}
	}
	old, _, _ := visibilityFromOracle(t, []bool{false, true, false})
	id := old.Identity()
	id.Generation++
	writer, _ := NewVisibilityWriter(t.Context(), id, 3, &visibilityMemoryFile{}, &visibilityMemoryFile{})
	if _, err := RebaseManualVisibility(t.Context(), old, 2, 3, 3, writer, func(context.Context, uint64) error { return nil }); !errors.Is(err, ErrHiddenRange) {
		t.Fatal(err)
	}
}
