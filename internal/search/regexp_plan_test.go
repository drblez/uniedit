package search

import (
	"crypto/sha256"
	"errors"
	"math"
	"testing"
)

// TestRegexpPlanAdmission проверяет число групп, освобождение допуска и отказ
// до разбора; план и реальная компиляция должны иметь одинаковый пик резервов.
func TestRegexpPlanAdmission(t *testing.T) {
	request := SearchRequest{Pattern: `(?P<a>я)(x)?(?:z{12})`, Regexp: true}
	a := &testAdmission{limit: 64 << 20}
	plan, err := PlanRegexp(t.Context(), request, a.reserve)
	if err != nil || plan.Groups != 3 || plan.PatternSHA256 != sha256.Sum256([]byte(request.Pattern)) || a.held != 0 || a.peak != plan.ParseBytes {
		t.Fatal(plan, a, err)
	}
	a.peak = 0
	matcher, err := NewMatcher(t.Context(), request, a.reserve)
	if err != nil || a.peak != plan.ParseBytes+plan.ProgramBytes || a.held != plan.ProgramBytes {
		t.Fatal(a, plan, err)
	}
	matcher.Close()
	if a.held != 0 {
		t.Fatal(a)
	}
	a.limit = plan.ParseBytes - 1
	if _, err := PlanRegexp(t.Context(), request, a.reserve); !errors.Is(err, ErrResource) || a.held != 0 {
		t.Fatal(a, err)
	}
	for _, pattern := range []string{`(?=x)`, `(x)\1`, `[`} {
		a.limit = 64 << 20
		if _, err := PlanRegexp(t.Context(), SearchRequest{Pattern: pattern, Regexp: true}, a.reserve); !errors.Is(err, ErrInvalid) || a.held != 0 {
			t.Fatal(pattern, a, err)
		}
	}
	if _, err := RegexpParseBytes(math.MaxUint64, true); !errors.Is(err, ErrResource) {
		t.Fatal(err)
	}
}
