package command

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
)

// commandTestAdmission допускает малый synthetic текст без подмены production RAM.
func commandTestAdmission(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() }

// TestParseP1Commands проверяет закрытую грамматику, literal параметры и числа.
func TestParseP1Commands(t *testing.T) {
	for _, trial := range []struct {
		text string
		want Command
	}{
		{`fInD "a b"`, Command{Kind: Find, Pattern: "a b"}},
		{`f "a b"`, Command{Kind: Find, Pattern: "a b"}},
		{`c "x" "y" ALL`, Command{Kind: Change, Pattern: "x", Replacement: "y", All: true}},
		{`x "skip"`, Command{Kind: Exclude, Pattern: "skip"}},
		{`l 42`, Command{Kind: Locate, Number: 42}},
		{`CHANGE "a\"b" "c\\d" aLl`, Command{Kind: Change, Pattern: `a"b`, Replacement: `c\d`, All: true}},
		{`CHANGE "x" ""`, Command{Kind: Change, Pattern: "x"}},
		{`LOCATE 1`, Command{Kind: Locate, Number: 1}},
		{`LOCATE 18446744073709551615`, Command{Kind: Locate, Number: math.MaxUint64}},
		{`context 0`, Command{Kind: Context}},
		{`CONTEXT 18446744073709551615`, Command{Kind: Context, Number: math.MaxUint64}},
		{`Only "Ошибка 🙂"`, Command{Kind: Only, Pattern: "Ошибка 🙂"}},
		{`exclude "skip"`, Command{Kind: Exclude, Pattern: "skip"}},
		{` RESET  ExClUdEd `, Command{Kind: ResetExcluded}},
		{`COLS`, Command{Kind: Columns}},
		{`COLS ON`, Command{Kind: Columns, Columns: ColumnsOn}},
		{`COLS off`, Command{Kind: Columns, Columns: ColumnsOff}},
	} {
		got, err := Parse(t.Context(), trial.text, commandTestAdmission)
		if err != nil || got != trial.want {
			t.Fatal(trial.text, got, trial.want, err)
		}
	}
}

// TestParseRejectsWholeInvalidInput не выполняет хвост/оболочку и не выводит
// исходные аргументы в сообщении, включая пути и потенциальные секреты.
func TestParseRejectsWholeInvalidInput(t *testing.T) {
	for _, text := range []string{"", `FIND`, `FIND ""`, `FIND x`, `FIND "x" extra`, `FIND "unterminated`, `FIND "bad\n"`, `FIND "x"; echo secret`, `CHANGE "x"`, `CHANGE "x" "y" ONE`, `RESET`, `RESET ALL`, `COLS MAYBE`, `LOCATE 0`, `LOCATE -1`, `LOCATE 18446744073709551616`, `CONTEXT -1`, `CONTEXT +1`, `CONTEXT 1x`, `CONTEXT "3"`, `ONLY ""`, `EXCLUDE "x" extra`, `$(touch secret)`, "FIND \"\xff\""} {
		got, err := Parse(t.Context(), text, commandTestAdmission)
		if !errors.Is(err, ErrSyntax) || got != (Command{}) {
			t.Fatal("invalid accepted", got, err)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatal("query leaked", err)
		}
		var syntax *SyntaxError
		if !errors.As(err, &syntax) || syntax.Offset > uint64(len(text)) {
			t.Fatal("unsafe position", err)
		}
	}
}

// TestCommandPreparationResourcesAndLongQuery проверяет отказ до lex allocation,
// release кредита и отсутствие фиксированного ограничения 64/256 КиБ или CONTEXT.
func TestCommandPreparationResourcesAndLongQuery(t *testing.T) {
	denied := errors.New("resource denied")
	called := false
	_, err := Parse(t.Context(), `FIND "private-secret"`, func(context.Context, uint64) (func(), error) { called = true; return nil, denied })
	if !called || !errors.Is(err, denied) {
		t.Fatal(err)
	}
	text := `ONLY "` + strings.Repeat("long 🙂 ", 150000) + `"`
	held := false
	released := false
	cmd, err := Parse(t.Context(), text, func(_ context.Context, bytes uint64) (func(), error) {
		if bytes < uint64(len(text)) {
			t.Fatal("underestimated")
		}
		held = true
		return func() { held = false; released = true }, nil
	})
	if err != nil || len(cmd.Pattern) < 1<<20 || held || !released {
		t.Fatal(len(cmd.Pattern), err, held, released)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = Parse(ctx, text, commandTestAdmission); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// FuzzCommandParser не запускает действия; любой успех обязан Validate и не
// допускает shell или числовое переполнение, любой отказ возвращает zero Command.
func FuzzCommandParser(f *testing.F) {
	for _, seed := range []string{`FIND "x"`, `CHANGE "a" "b" ALL`, `CONTEXT 0`, `CONTEXT -1`, `ONLY "a\"b"`, `RESET EXCLUDED`, `COLS`, "\xff"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		result, err := Parse(t.Context(), text, commandTestAdmission)
		if err == nil {
			if result.Validate() != nil {
				t.Fatal(result)
			}
		} else if result != (Command{}) {
			t.Fatal("partial command", result)
		}
	})
}
