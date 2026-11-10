package app

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/command"
	"testing"
)

// TestLineIdentityMapping подтверждает обратимость только исходных identities:
// CC/R/новые пустые строки не наследуют ручные исключения, MM наследует.
func TestLineIdentityMapping(t *testing.T) {
	for _, marks := range [][]command.LineMark{
		{{Line: 2, Text: "I2"}}, {{Line: 2, Text: "R2"}}, {{Line: 2, Text: "D2"}},
		{{Line: 2, Text: "MM"}, {Line: 3, Text: "MM"}, {Line: 5, Text: "A"}},
		{{Line: 2, Text: "CC"}, {Line: 3, Text: "CC"}, {Line: 5, Text: "A"}},
	} {
		active := 0
		admit := func(context.Context, uint64) (func(), error) { active++; return func() { active-- }, nil }
		plan, err := command.PlanLines(t.Context(), 6, marks, admit)
		if err != nil {
			t.Fatal(err)
		}
		m, err := newLineSourceMapping(t.Context(), plan, admit)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[uint64]bool{}
		for line := uint64(1); line <= plan.Records; line++ {
			old, ok := m.sourceOf(line)
			if !ok {
				continue
			}
			if seen[old] {
				t.Fatal("duplicate identity", old)
			}
			seen[old] = true
			back, ok := m.outputOf(old)
			if !ok || back != line {
				t.Fatal(line, old, back)
			}
		}
		m.close()
		m.close()
		plan.Close()
		if active != 0 {
			t.Fatal("leaked admission", active)
		}
	}
}
