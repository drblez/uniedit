package structured

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// freeAdmission моделирует успешное выделение с обязательным release.
func freeAdmission(context.Context, uint64) (func(), error) { return func() {}, nil }

// TestJSONPreservesLexemes проверяет порядок/дубли/числа без map/float.
func TestJSONPreservesLexemes(t *testing.T) {
	input := `{"z":9007199254740993123456789,"a":1e+999,"z":"a\\b\u0041","arr":[true,null,-0.00]}`
	var output bytes.Buffer
	if err := FormatJSON(t.Context(), strings.NewReader(input), &output, JSONOptions{Admit: freeAdmission}); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"z\": 9007199254740993123456789,\n  \"a\": 1e+999,\n  \"z\": \"a\\\\b\\u0041\",\n  \"arr\": [\n    true,\n    null,\n    -0.00\n  ]\n}"
	if output.String() != want {
		t.Fatalf("%q", output.String())
	}
	if err := ValidateJSON(t.Context(), strings.NewReader(output.String()), JSONOptions{Admit: freeAdmission}); err != nil {
		t.Fatal(err)
	}
}

// TestJSONInvalidPositions проверяет исходные координаты и закрытую грамматику.
func TestJSONInvalidPositions(t *testing.T) {
	for _, input := range []string{"", `[1,]`, `{"a":}`, `{"a":1,}`, `[01]`, `[1.]`, `[+1]`, `[true false]`, `{} {}`, "\"a\nb\"", "\"\xff\"", `["\q"]`} {
		if err := ValidateJSON(t.Context(), strings.NewReader(input), JSONOptions{Admit: freeAdmission}); err == nil {
			t.Fatal("accepted", input)
		}
	}
	err := ValidateJSON(t.Context(), strings.NewReader("\n\n{\"a\":}\n"), JSONOptions{Lines: true, Admit: freeAdmission})
	var problem *SyntaxError
	if !errors.As(err, &problem) || problem.Position.Line != 3 || problem.Position.Column != 6 {
		t.Fatal(err)
	}
}

// TestJSONLinesAndQuery проверяет физические пустые строки и исходные spans.
func TestJSONLinesAndQuery(t *testing.T) {
	input := "\n\n{\"name\":\"name\",\"x\":123}\r\n[\"other\"]\n"
	var out bytes.Buffer
	var hits []JSONEvent
	opts := JSONOptions{Lines: true, Admit: freeAdmission, Query: &JSONQuery{Pattern: "name", Keys: true}, Visit: func(e JSONEvent) error {
		if e.Match {
			hits = append(hits, e)
		}
		return nil
	}}
	if err := FormatJSON(t.Context(), strings.NewReader(input), &out, opts); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{\"name\":\"name\",\"x\":123}\n[\"other\"]\n" {
		t.Fatal(out.String())
	}
	if len(hits) != 1 || !hits[0].Key || hits[0].Start.Offset != 3 || hits[0].Start.Line != 3 || hits[0].End.Offset != 9 {
		t.Fatal(hits)
	}
	for _, input := range []string{"\n\n{\n}\n", "1 2\n", "[1,\n2]\n"} {
		if ValidateJSON(t.Context(), strings.NewReader(input), JSONOptions{Lines: true, Admit: freeAdmission}) == nil {
			t.Fatal(input)
		}
	}
}

// TestJSONResourcesCancelAndHugeToken проверяет потоковый токен и release стека.
func TestJSONResourcesCancelAndHugeToken(t *testing.T) {
	var leases int
	admit := func(ctx context.Context, n uint64) (func(), error) { leases++; return func() { leases-- }, nil }
	input := io.MultiReader(strings.NewReader(`["`), io.LimitReader(zeroJSONReader{}, 2<<20), strings.NewReader(`"]`))
	if err := FormatJSON(t.Context(), input, io.Discard, JSONOptions{Admit: admit}); err != nil {
		t.Fatal(err)
	}
	if leases != 0 {
		t.Fatal("leak", leases)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(ValidateJSON(ctx, strings.NewReader(`{}`), JSONOptions{Admit: admit}), context.Canceled) {
		t.Fatal("cancel")
	}
	denied := errors.New("denied")
	if !errors.Is(FormatJSON(t.Context(), strings.NewReader(`[[1]]`), io.Discard, JSONOptions{Admit: func(context.Context, uint64) (func(), error) { return nil, denied }}), denied) {
		t.Fatal("admission")
	}
}

// zeroJSONReader даёт произвольную длину допустимого тела без хранения токена.
type zeroJSONReader struct{}

func (zeroJSONReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

// FuzzJSONValidation сверяет принятие грамматики с устойчивостью парсера.
func FuzzJSONValidation(f *testing.F) {
	for _, s := range []string{`{}`, `{"a":[1,true,"a"]}`, `[1,]`, "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		err := ValidateJSON(t.Context(), strings.NewReader(s), JSONOptions{Admit: freeAdmission})
		if utf8.ValidString(s) && (err == nil) != json.Valid([]byte(s)) {
			t.Fatalf("grammar mismatch %q: %v", s, err)
		}
	})
}

// TestJSONQueryEscapesAndFolds проверяет роли и исходные ranges закрытых контейнеров.
func TestJSONQueryEscapesAndFolds(t *testing.T) {
	input := `{"\u0061":"a","a":123,"array":["\uD83D\uDE00",{"a":"x"}]}`
	for _, trial := range []struct {
		pattern      string
		keys, values bool
		count        int
	}{{"a", true, false, 4}, {"a", false, true, 1}, {"123", false, true, 1}, {"😀", false, true, 1}} {
		var events []JSONEvent
		opts := JSONOptions{Admit: freeAdmission, Query: &JSONQuery{Pattern: trial.pattern, Keys: trial.keys, Values: trial.values}, Visit: func(e JSONEvent) error {
			if e.Match {
				events = append(events, e)
			}
			return nil
		}}
		if err := ValidateJSON(t.Context(), strings.NewReader(input), opts); err != nil {
			t.Fatal(err)
		}
		if len(events) != trial.count {
			t.Fatal(trial, events)
		}
		for _, e := range events {
			if e.Start.Offset >= e.End.Offset || e.End.Offset > uint64(len(input)) {
				t.Fatal(e)
			}
		}
	}
	var folds []JSONEvent
	if err := ValidateJSON(t.Context(), strings.NewReader(input), JSONOptions{Admit: freeAdmission, Visit: func(e JSONEvent) error {
		if e.Kind == "object" || e.Kind == "array" {
			folds = append(folds, e)
		}
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if len(folds) != 3 || folds[2].Start.Offset != 0 || folds[2].End.Offset != uint64(len(input)) {
		t.Fatal(folds)
	}
}

// TestJSONMidReadCancellation сохраняет первопричину отмены во всех типах лексем.
func TestJSONMidReadCancellation(t *testing.T) {
	for _, input := range []string{`[1e`, `{"a":"\u`, `{"a":"abc`, `{"a":tru`} {
		err := ValidateJSON(t.Context(), io.MultiReader(strings.NewReader(input), jsonCancelReader{}), JSONOptions{Admit: freeAdmission})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%q: %v", input, err)
		}
	}
}

// jsonCancelReader моделирует отменённое I/O после уже полученного префикса.
type jsonCancelReader struct{}

func (jsonCancelReader) Read([]byte) (int, error) { return 0, context.Canceled }

// TestJSONDiskBeyond256MiB запускается приёмочным сценарием: большой скаляр
// действительно пишется на диск, а вход не хранится одним массивом в памяти.
func TestJSONDiskBeyond256MiB(t *testing.T) {
	base := os.Getenv("UNIEDIT_STRUCTURED_LARGE_DIR")
	if base == "" {
		t.Skip("large acceptance scenario")
	}
	file, err := os.CreateTemp(base, "json-draft-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	const size = 257 << 20
	var peak, current uint64
	admission := func(ctx context.Context, n uint64) (func(), error) {
		current += n
		peak = max(peak, current)
		return func() { current -= n }, ctx.Err()
	}
	input := io.MultiReader(strings.NewReader(`{"payload":"`), io.LimitReader(zeroJSONReader{}, size), strings.NewReader(`","n":123456789012345678901234567890}`))
	if err = FormatJSON(t.Context(), input, file, JSONOptions{Admit: admission}); err != nil {
		t.Fatal(err)
	}
	if err = file.Sync(); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() <= size {
		t.Fatal("truncated output", err)
	}
	if peak > 1<<20 || current != 0 {
		t.Fatal("unbounded/leaked admission", peak, current)
	}
	if _, err = file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	if err = ValidateJSON(t.Context(), file, JSONOptions{Admit: admission}); err != nil {
		t.Fatal(err)
	}
	t.Logf("JSON_LARGE bytes=%d admitted_peak=%d", info.Size(), peak)
}
