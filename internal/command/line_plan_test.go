package command

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
)

// lineAdmission допускает только синтетические планы теста, не подменяет production governor.
func lineAdmission(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() }

// renderLinePlan — независимый LF record oracle, включая пустую строку EOF.
func renderLinePlan(t *testing.T, input string, marks []LineMark) string {
	t.Helper()
	rows := strings.Split(input, "\n")
	p, err := PlanLines(t.Context(), uint64(len(rows)), marks, lineAdmission)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var result []string
	for _, segment := range p.Segments {
		for range segment.Repeat {
			if segment.Blank {
				result = append(result, "")
			} else {
				result = append(result, rows[segment.First-1:segment.Last]...)
			}
		}
	}
	bytes, err := p.Measure(t.Context(), 1, func(first, last uint64) (LineMeasure, error) {
		s := strings.Join(rows[first-1:last], "\n")
		ending := uint64(0)
		if last < uint64(len(rows)) {
			ending = 1
		}
		return LineMeasure{BodyBytes: uint64(len(s)), EndingBytes: ending}, nil
	}, func(context.Context, uint64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	output := strings.Join(result, "\n")
	if uint64(len(output)) != bytes {
		t.Fatal("measure", bytes, len(output))
	}
	return output
}

// TestLinePlanFormsAndEOF проверяет положительные counts, пары и исходные координаты.
func TestLinePlanFormsAndEOF(t *testing.T) {
	for _, trial := range []struct {
		input string
		marks []LineMark
		want  string
	}{
		{"a\nb\nc", []LineMark{{1, "I2"}}, "a\n\n\nb\nc"},
		{"a\nb\nc", []LineMark{{2, "D2"}}, "a"},
		{"a\nb\nc", []LineMark{{1, "r2"}}, "a\na\na\nb\nc"},
		{"a\nb\nc\nd", []LineMark{{2, "DD"}, {3, "DD"}}, "a\nd"},
		{"a\nb\nc\nd", []LineMark{{1, "CC"}, {2, "CC"}, {4, "A"}}, "a\nb\nc\nd\na\nb"},
		{"a\nb\nc\nd", []LineMark{{3, "MM"}, {4, "MM"}, {1, "B"}}, "c\nd\na\nb"},
		{"a\nb\nc\nd", []LineMark{{1, "C2"}, {4, "A"}}, "a\nb\nc\nd\na\nb"},
		{"a\nb\nc\nd", []LineMark{{3, "M2"}, {1, "B"}}, "c\nd\na\nb"},
		{"a\nb\nc\nd", []LineMark{{2, "RR"}, {3, "RR"}}, "a\nb\nc\nb\nc\nd"},
		{"a\n", []LineMark{{2, "D"}}, "a"},
		{"a", []LineMark{{1, "I"}}, "a\n"},
		{"a\n", []LineMark{{2, "R2"}}, "a\n\n\n"},
		{"a\nb\nc", []LineMark{{3, "R"}}, "a\nb\nc\nc"},
		{"a\nb\nc\nd", []LineMark{{1, "I"}, {3, "XX"}, {4, "XX"}}, "a\n\nb\nc\nd"},
	} {
		if got := renderLinePlan(t, trial.input, trial.marks); got != trial.want {
			t.Fatalf("%v: %q != %q", trial.marks, got, trial.want)
		}
	}
}

// TestLinePlanRejectsWholeBatch проверяет неоднозначность/пересечения/overflow до эффектов.
func TestLinePlanRejectsWholeBatch(t *testing.T) {
	for _, marks := range [][]LineMark{
		{{0, "I"}}, {{5, "D"}}, {{1, "I0"}}, {{1, "D-1"}}, {{1, "R18446744073709551616"}}, {{4, "X2"}}, {{1, "DD"}},
		{{4, "C2"}, {1, "B"}}, {{3, "M3"}, {1, "A"}}, {{1, "RR"}}, {{1, "RR"}, {4, "RR"}, {2, "D"}},
		{{1, "MM"}, {3, "MM"}, {2, "A"}}, {{1, "CC"}, {3, "CC"}}, {{1, "A"}}, {{1, "I"}, {1, "D"}},
		{{1, "DD"}, {4, "DD"}, {2, "R"}}, {{1, "XX"}, {4, "XX"}, {2, "D"}},
	} {
		if p, err := PlanLines(t.Context(), 4, marks, lineAdmission); err == nil {
			p.Close()
			t.Fatal("accepted", marks)
		}
	}
	p, err := PlanLines(t.Context(), 1, []LineMark{{1, "R18446744073709551614"}}, lineAdmission)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	denied := errors.New("space")
	if _, err = p.Measure(t.Context(), 1, func(uint64, uint64) (LineMeasure, error) { return LineMeasure{BodyBytes: math.MaxUint64}, nil }, func(context.Context, uint64) error { return denied }); err == nil {
		t.Fatal("overflow")
	}
	p2, err := PlanLines(t.Context(), 1, []LineMark{{1, "I1000000"}}, lineAdmission)
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if _, err = p2.Measure(t.Context(), 1, func(uint64, uint64) (LineMeasure, error) { return LineMeasure{}, nil }, func(context.Context, uint64) error { return denied }); !errors.Is(err, denied) {
		t.Fatal("space preflight", err)
	}
}

// TestLinePlanCancelAdmission проверяет отсутствие owned плана при отказе ресурсов.
func TestLinePlanCancelAdmission(t *testing.T) {
	denied := errors.New("memory")
	if p, err := PlanLines(t.Context(), 1, []LineMark{{1, "I"}}, func(context.Context, uint64) (func(), error) { return nil, denied }); p != nil || !errors.Is(err, denied) {
		t.Fatal(p, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := PlanLines(ctx, 1, []LineMark{{1, "I"}}, lineAdmission); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestLinePlanPropertySingleOperations сверяет случайные планы с независимым splice oracle.
func TestLinePlanPropertySingleOperations(t *testing.T) {
	random := rand.New(rand.NewSource(57))
	for trial := 0; trial < 1000; trial++ {
		n := 1 + random.Intn(20)
		rows := make([]string, n)
		for i := range rows {
			rows[i] = fmt.Sprintf("row%d", i)
		}
		if trial%2 == 0 {
			rows[n-1] = ""
		}
		at := random.Intn(n)
		count := 1 + random.Intn(5)
		kind := []string{"I", "D", "R"}[random.Intn(3)]
		var want []string
		switch kind {
		case "I":
			want = append(want, rows[:at+1]...)
			want = append(want, make([]string, count)...)
			want = append(want, rows[at+1:]...)
		case "D":
			count = min(count, n-at)
			want = append(want, rows[:at]...)
			want = append(want, rows[at+count:]...)
		case "R":
			want = append(want, rows[:at+1]...)
			for range count {
				want = append(want, rows[at])
			}
			want = append(want, rows[at+1:]...)
		}
		got := renderLinePlan(t, strings.Join(rows, "\n"), []LineMark{{Line: uint64(at + 1), Text: fmt.Sprintf("%s%d", kind, count)}})
		if got != strings.Join(want, "\n") {
			t.Fatal(trial, kind, count, got, want)
		}
	}
}

// FuzzLinePlanClosedGrammar проверяет malformed counts и checked length без исполнения.
func FuzzLinePlanClosedGrammar(f *testing.F) {
	for _, s := range []string{"I1", "R18446744073709551615", "DD", "X", "; rm", "D-1"} {
		f.Add(s, uint64(1))
	}
	f.Fuzz(func(t *testing.T, text string, line uint64) {
		p, err := PlanLines(t.Context(), 4, []LineMark{{Line: line, Text: text}}, lineAdmission)
		if err != nil {
			return
		}
		defer p.Close()
		_, _ = p.Measure(t.Context(), 1, func(first, last uint64) (LineMeasure, error) {
			return LineMeasure{BodyBytes: (last - first + 1) * 7, EndingBytes: 1}, nil
		}, func(context.Context, uint64) error { return nil })
	})
}
