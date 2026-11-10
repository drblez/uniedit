package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// replacementTestGate исполняет только малые синтетические выражения теста;
// поставочная реализация использует отдельный процесс/ComputeGate watchdog.
type replacementTestGate struct{}

// RunRegexp исполняет малый callback синхронно, проверив контекст теста.
func (replacementTestGate) RunRegexp(ctx context.Context, run func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return run()
}

// replacementTestScanner связывает domain matcher с малой prepared line теста.
type replacementTestScanner struct{ m *search.Matcher }

// ScanCaptures допускает только test fixture line и вызывает настоящий matcher.
func (s replacementTestScanner) ScanCaptures(ctx context.Context, line search.PreparedLine, emit func(search.LineMatch) error) error {
	return line.Materialize(ctx, replacementTestAdmission, func(data []byte) error { return s.m.ScanLine(ctx, data, replacementTestGate{}, emit) })
}

// TestRegexpReplaceLongUnicodeAndEmptyRoot проверяет границы UTF-8 chunks и
// нулевое совпадение пустого root, не ограничивая output размером строки/окна.
func TestRegexpReplaceLongUnicodeAndEmptyRoot(t *testing.T) {
	for _, trial := range []struct{ input, pattern, replacement, want string }{{strings.Repeat("я€🙂x", 20000) + "\r\n", `(?P<body>.+)`, `${body}${body}`, strings.Repeat("я€🙂x", 40000) + "\r\n"}, {"", `^$`, "X", "X"}} {
		e, _ := testEditor(t, document.UTF8, trial.input)
		input, scanner, p := prepareRegexpReplacement(t, e, trial.pattern, trial.replacement)
		if err := e.ReplaceRegexp(t.Context(), e.Document.Snapshot().Revision, input, scanner, p, 1); err != nil {
			t.Fatal(err)
		}
		if editorText(t, e) != trial.want {
			t.Fatal("long/empty bytes", len(editorText(t, e)), len(trial.want))
		}
	}
}

// replacementTestAdmission не заменяет production governor; допускает малые fixtures.
func replacementTestAdmission(ctx context.Context, _ uint64) (func(), error) {
	return func() {}, ctx.Err()
}

// prepareRegexpReplacement готовит настоящий matcher/template на малом domain input.
func prepareRegexpReplacement(t *testing.T, e *Editor, pattern, template string) (search.JobInput, replacementTestScanner, *search.Replacement) {
	t.Helper()
	ctx := t.Context()
	state := e.Document.Snapshot()
	input, err := search.NewRootInput(search.SearchVersion{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision}, e.Root, e.Resolver(), &editTestFile{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := search.NewMatcher(ctx, search.SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true}, replacementTestAdmission)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	var names []string
	if err = m.GroupNames(ctx, func(_ uint64, name string) error { names = append(names, name); return nil }); err != nil {
		t.Fatal(err)
	}
	p, err := search.NewReplacement(ctx, template, names, replacementTestAdmission)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return input, replacementTestScanner{m}, p
}

// TestRegexpReplaceWholeRootSingleCommitAndUndo проверяет семь codecs, groups,
// empty/optional captures, исходные EOL и ровно одну revision/undo транзакцию.
func TestRegexpReplaceWholeRootSingleCommitAndUndo(t *testing.T) {
	for _, codec := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		t.Run(string(codec), func(t *testing.T) {
			original := strings.Repeat("ab\r\na\rb\n", 30)
			e, _ := testEditor(t, codec, original)
			before := e.Document.Snapshot()
			input, scanner, plan := prepareRegexpReplacement(t, e, `(?P<word>a)(b)?`, `[${word}:$2:$$]`)
			if err := e.ReplaceRegexp(t.Context(), before.Revision, input, scanner, plan, 73); err != nil {
				t.Fatal(err)
			}
			want := strings.Repeat("[a:b:$]\r\n[a::$]\rb\n", 30)
			if got := editorText(t, e); got != want {
				t.Fatal("expanded bytes", len(got), len(want))
			}
			if e.Document.Snapshot().Revision != before.Revision+1 {
				t.Fatal("more than one Commit")
			}
			if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil {
				t.Fatal(err)
			}
			if editorText(t, e) != original {
				t.Fatal("undo")
			}
			if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, true); err != nil {
				t.Fatal(err)
			}
			if editorText(t, e) != want {
				t.Fatal("redo")
			}
		})
	}
}

// TestRegexpReplaceRejectsStaleAndUnconfirmedInput не публикует даже уже
// подготовленный output при сбое поздней строки или несовпадении root/revision.
func TestRegexpReplaceRejectsStaleAndUnconfirmedInput(t *testing.T) {
	for _, failure := range []string{"scan", "verify", "stale"} {
		t.Run(failure, func(t *testing.T) {
			e, _ := testEditor(t, document.UTF8, "a\na\n")
			before := e.Document.Snapshot()
			root := e.Root
			input, scanner, p := prepareRegexpReplacement(t, e, "a", "X")
			switch failure {
			case "scan":
				original := input.Scan
				input.Scan = func(ctx context.Context, c *search.Checkpoint, observer func(uint64, []byte) error, emit func(search.PreparedLine) error) error {
					return original(ctx, c, observer, func(line search.PreparedLine) error {
						if err := emit(line); err != nil {
							return err
						}
						return context.Canceled
					})
				}
			case "verify":
				calls := 0
				input.Verify = func(context.Context) error {
					calls++
					if calls > 1 {
						return context.Canceled
					}
					return nil
				}
			case "stale":
				input.Version.Revision++
			}
			err := e.ReplaceRegexp(t.Context(), before.Revision, input, scanner, p, 1)
			if err == nil || !errors.Is(err, context.Canceled) && !errors.Is(err, document.ErrStale) {
				t.Fatal(err)
			}
			if e.Root != root || e.Document.Snapshot().Revision != before.Revision || editorText(t, e) != "a\na\n" || e.Document.Snapshot().Dirty != before.Dirty {
				t.Fatal("partial commit")
			}
		})
	}
}
