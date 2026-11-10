package search

import (
	"encoding/json"
	"os"
	"regexp/syntax"
	"strings"
	"testing"
	"time"
)

// TestRegexpCostProfile измеряет production Matcher с независимыми P (размер
// regexp программы), n (байты строки), r (совпадения одного FindAll). Три пробы
// каждого случая не доказывают асимптотику; верхняя оценка следует из алгоритма.
// Отдельный неблагоприятный R-05 связывает r=n и показывает цену повторных suffix.
func TestRegexpCostProfile(t *testing.T) {
	if os.Getenv("UNIEDIT_REGEXP_PROFILE") != "1" {
		t.Skip("profile-regexp.py")
	}
	measure := func(kind, pattern, text string, p, n, r int) {
		t.Helper()
		tree, err := syntax.Parse(pattern, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		program, err := syntax.Compile(tree.Simplify())
		if err != nil {
			t.Fatal(err)
		}
		admission := &testAdmission{limit: 1 << 30}
		matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true}, admission.reserve)
		if err != nil {
			t.Fatal(err)
		}
		gate := &directCompute{}
		samples := make([]float64, 0, 3)
		counts := make([]int, 0, 3)
		for i := 0; i < 3; i++ {
			count := 0
			started := time.Now()
			err = matcher.ScanLine(t.Context(), []byte(text), gate, func(LineMatch) error { count++; return nil })
			samples = append(samples, float64(time.Since(started).Nanoseconds())/1e6)
			counts = append(counts, count)
			if err != nil || count != r {
				t.Fatal(err, count, r)
			}
		}
		matcher.Close()
		if gate.calls != 3 || admission.held != 0 {
			t.Fatal(gate, admission)
		}
		data, err := json.Marshal(map[string]any{"case": kind, "pattern_groups": p, "program_instructions": len(program.Inst), "input_bytes": n, "matches_per_call": r, "observed_matches": counts, "raw_ms": samples, "peak_admitted_bytes": admission.peak})
		if err != nil {
			t.Fatal(err)
		}
		t.Log("REGEXP_MEASUREMENT " + string(data))
	}
	for _, p := range []int{1, 8, 32} {
		for _, n := range []int{1024, 8192, 65536} {
			for _, r := range []int{1, 4, 16} {
				// r букв b разбивают n байтов на равные части. Каждый b даёт одно
				// совпадение, поэтому r меняется независимо от n и размера программы.
				part := strings.Repeat("a", n/r-1) + "b"
				measure("independent-P-n-r", strings.Repeat("(a?)", p)+"b", strings.Repeat(part, r), p, n, r)
			}
		}
	}
	for _, n := range []int{512, 1024, 2048, 4096} {
		measure("R-05", `.*[^A-Z]|[A-Z]`, strings.Repeat("A", n), 0, n, n)
	}
}
