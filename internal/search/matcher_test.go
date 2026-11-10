package search

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// directCompute исполняет только малые unit-примеры; таймаут реального worker
// отдельно проверяется supervisor integration, без обещания прерывания горутины.
type directCompute struct{ calls int }

// RunRegexp учитывает число вызовов и не скрывает отмену перед входом.
func (g *directCompute) RunRegexp(ctx context.Context, action func() error) error {
	g.calls++
	if err := ctx.Err(); err != nil {
		return err
	}
	return action()
}

// rejectedCompute моделирует терминальный ответ watchdog без входа в вычисление.
type rejectedCompute struct{ err error }

// RunRegexp возвращает заданную причину, не исполняя непринятую строку.
func (g rejectedCompute) RunRegexp(context.Context, func() error) error { return g.err }

// testAdmission проверяет удержание и освобождение фактического кредита памяти.
type testAdmission struct{ limit, held, peak uint64 }

// reserve отклоняет превышение бюджета до выделения прикладных массивов.
func (a *testAdmission) reserve(ctx context.Context, bytes uint64) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if bytes > a.limit-a.held {
		return nil, ErrResource
	}
	a.held += bytes
	a.peak = max(a.peak, a.held)
	return func() { a.held -= bytes }, nil
}

// TestMatcherSemantics проверяет координаты, Unicode слова, якоря, пустые
// совпадения и captures; ожидаемые диапазоны заданы независимо от движка.
func TestMatcherSemantics(t *testing.T) {
	for _, tt := range []struct {
		name, pattern, text string
		regexp, exact, word bool
		want                []Match
	}{
		{"literal", "σ", "Σςσ", false, false, false, []Match{{0, 2}, {2, 4}, {4, 6}}},
		{"word", "я", "я яя _я я!", false, true, true, []Match{{0, 2}, {12, 14}}},
		{"overlap", "aba", "ababa", false, true, false, []Match{{0, 3}, {2, 5}}},
		{"anchors", `^я.*я$`, "я🙂я", true, true, false, []Match{{0, 8}}},
		{"empty", `(?:)`, "я🙂", true, true, false, []Match{{0, 0}, {2, 2}, {6, 6}}},
		{"empty-after-nonempty", `a*`, "aя", true, true, false, []Match{{0, 1}, {3, 3}}},
		{"regexp-word", `я+`, "я яя _я я!", true, true, true, []Match{{0, 2}, {3, 7}, {12, 14}}},
		{"regexp-fold", `σ`, "Σςσ", true, false, false, []Match{{0, 2}, {2, 4}, {4, 6}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			budget := &testAdmission{limit: 64 << 20}
			matcher, err := NewMatcher(t.Context(), SearchRequest{ID: 1, Scope: CurrentScope, Pattern: tt.pattern, Regexp: tt.regexp, CaseSensitive: tt.exact, WholeWord: tt.word}, budget.reserve)
			if err != nil {
				t.Fatal(err)
			}
			var got []Match
			gate := &directCompute{}
			err = matcher.ScanLine(t.Context(), []byte(tt.text), gate, func(m LineMatch) error { got = append(got, m.Match); return nil })
			matcher.Close()
			if err != nil || !reflect.DeepEqual(got, tt.want) || budget.held != 0 || (tt.regexp && gate.calls != 1) {
				t.Fatal(got, tt.want, err, budget, gate)
			}
		})
	}
}

// TestPreparedLiteralParity проверяет resident оптимизацию и streaming fallback
// независимо от неё: перекрытия, Unicode, word/fold и длинные pattern/строки.
func TestPreparedLiteralParity(t *testing.T) {
	for _, test := range []struct {
		pattern, text string
		exact, word   bool
	}{
		{"aba", "ababa", true, false}, {"я🙂", "я🙂я🙂", true, false},
		{"σ", "Σςσ", false, false}, {"я", "я яя _я я!", true, true},
		{strings.Repeat("я", 40), strings.Repeat("я", 100), true, false},
		{"ERROR", strings.Repeat("x", lineBufferBytes+3) + "ERROR", true, false},
		{"x", "", true, false}, {"я", "🙂x", true, false},
	} {
		budget := &testAdmission{limit: 64 << 20}
		matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: test.pattern, CaseSensitive: test.exact, WholeWord: test.word}, budget.reserve)
		if err != nil {
			t.Fatal(err)
		}
		var want, got []Match
		err = matcher.ScanStream(t.Context(), func(emit func([]byte) error) error { return emit([]byte(test.text)) }, func(m Match) error { want = append(want, m); return nil })
		if err != nil {
			t.Fatal(err)
		}
		err = ScanLines(t.Context(), func(emit func([]byte) error) error { return emit([]byte(test.text)) }, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, lineScratch(t), func(line PreparedLine) error {
			return matcher.ScanPrepared(t.Context(), line, func(m Match) error { got = append(got, m); return nil })
		})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal(test.pattern, got, want, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err = matcher.ScanPrepared(ctx, PreparedLine{}, func(Match) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		stop := errors.New("stop")
		line := PreparedLine{short: []byte(test.pattern), Bytes: uint64(len(test.pattern))}
		if err = matcher.ScanPrepared(t.Context(), line, func(Match) error { return stop }); !errors.Is(err, stop) {
			t.Fatal(err)
		}
		matcher.Close()
	}
}

// TestMatcherCapturesAndNoResultCutoff проверяет группы и выдачу больше прежних
// 65536 совпадений без ограничения количества или пропуска хвоста.
func TestMatcherCapturesAndNoResultCutoff(t *testing.T) {
	budget := &testAdmission{limit: 256 << 20}
	matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: `(?P<letter>я)(x)?`, Regexp: true, CaseSensitive: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	defer matcher.Close()
	count := 0
	err = matcher.ScanLine(t.Context(), []byte(strings.Repeat("я", 131073)), &directCompute{}, func(m LineMatch) error {
		start := 2 * count
		if !reflect.DeepEqual(m.Captures, []Capture{{start, start + 2}, {start, start + 2}, {-1, -1}}) {
			t.Fatal(count, m)
		}
		count++
		return nil
	})
	if err != nil || count != 131073 {
		t.Fatal(count, err)
	}
}

// TestMatcherAdmissionAndFailure проверяет отсутствие вызова до допуска и
// отсутствие ложного успеха после ошибок emit/вычисления/отмены.
func TestMatcherAdmissionAndFailure(t *testing.T) {
	budget := &testAdmission{limit: 64 << 20}
	matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: `(a)`, Regexp: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	gate := &directCompute{}
	budget.limit = budget.held + 1
	if err = matcher.ScanLine(t.Context(), []byte("aaaa"), gate, func(LineMatch) error { t.Fatal("emit до допуска"); return nil }); !errors.Is(err, ErrResource) || gate.calls != 0 {
		t.Fatal(err, gate)
	}
	budget.limit = 64 << 20
	stop := errors.New("ошибка потребителя")
	if err = matcher.ScanLine(t.Context(), []byte("aaaa"), gate, func(LineMatch) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = matcher.ScanLine(ctx, []byte("aaaa"), gate, func(LineMatch) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	matcher.Close()
	matcher.Close()
	if budget.held != 0 {
		t.Fatal(budget)
	}
}

// TestMatcherTimeLimitKeepsConfirmedPrefix отделяет результат прошлой строки от
// отказа текущего вызова. Повтор с увеличенным бюджетом применяется к текущей строке.
func TestMatcherTimeLimitKeepsConfirmedPrefix(t *testing.T) {
	budget := &testAdmission{limit: 64 << 20}
	request := SearchRequest{Pattern: `a`, Regexp: true, RegexpCallBudget: time.Millisecond}
	matcher, err := NewMatcher(t.Context(), request, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	defer matcher.Close()
	confirmed := 0
	emit := func(LineMatch) error { confirmed++; return nil }
	if err = matcher.ScanLine(t.Context(), []byte("aa"), &directCompute{}, emit); err != nil {
		t.Fatal(err)
	}
	timeLimit := errors.New("TimeLimit")
	if err = matcher.ScanLine(t.Context(), []byte("aaa"), rejectedCompute{timeLimit}, emit); !errors.Is(err, timeLimit) || confirmed != 2 {
		t.Fatal(confirmed, err)
	}
	request.RegexpCallBudget = time.Minute
	retry, err := NewMatcher(t.Context(), request, budget.reserve)
	if err != nil || request.CallBudget() != time.Minute {
		t.Fatal(err)
	}
	defer retry.Close()
	if err = retry.ScanLine(t.Context(), []byte("aaa"), &directCompute{}, emit); err != nil || confirmed != 5 {
		t.Fatal(confirmed, err)
	}
}

// TestMatcherRejectsInvalidInputs проверяет синтаксис до старта; строка с
// недопустимым байтом обрабатывается как символ, закрытый matcher не переиспользуется.
func TestMatcherRejectsInvalidInputs(t *testing.T) {
	budget := &testAdmission{limit: 64 << 20}
	for _, pattern := range []string{`(?<=a)b`, `(a)\1`, `[`, string([]byte{0xff})} {
		m, err := NewMatcher(t.Context(), SearchRequest{Pattern: pattern, Regexp: true}, budget.reserve)
		if err == nil || m != nil || budget.held != 0 {
			t.Fatal(pattern, err, budget)
		}
	}
	m, err := NewMatcher(t.Context(), SearchRequest{Pattern: "", Regexp: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	var hits []Match
	if err = m.ScanLine(t.Context(), []byte{0xff}, &directCompute{}, func(hit LineMatch) error { hits = append(hits, hit.Match); return nil }); err != nil || !reflect.DeepEqual(hits, []Match{{0, 0}, {1, 1}}) {
		t.Fatal(hits, err)
	}
	m.Close()
	if err = m.ScanLine(t.Context(), nil, &directCompute{}, func(LineMatch) error { return nil }); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

// TestRegexpR05Profile сохраняет рост времени неблагоприятного шаблона без
// утверждения линейности FindAll; числа не служат нестабильным порогом unit-теста.
func TestRegexpR05Profile(t *testing.T) {
	budget := &testAdmission{limit: 256 << 20}
	matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: `.*[^A-Z]|[A-Z]`, Regexp: true, CaseSensitive: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	defer matcher.Close()
	for _, size := range []int{256, 512, 1024} {
		count := 0
		start := time.Now()
		err = matcher.ScanLine(t.Context(), []byte(strings.Repeat("A", size)), &directCompute{}, func(LineMatch) error { count++; return nil })
		t.Logf("R05 bytes=%d matches=%d elapsed=%s", size, count, time.Since(start))
		if err != nil || count != size {
			t.Fatal(count, err)
		}
	}
}
