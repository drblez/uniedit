package app

import (
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
)

// lineTestOptions допускает малые fixtures и вызывает отдельный preflight до Commit.
func lineTestOptions() LineCommandOptions {
	return LineCommandOptions{Admit: replacementTestAdmission, Space: func(ctx context.Context, _ uint64) error { return ctx.Err() }}
}

// TestLineCommandsMixedEOLAndCodecs сохраняет EOL исходных записей во всех codecs.
func TestLineCommandsMixedEOLAndCodecs(t *testing.T) {
	for _, codec := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		for _, trial := range []struct {
			input string
			marks []command.LineMark
			want  string
		}{
			{"a\r\nb\rc\nd", []command.LineMark{{Line: 2, Text: "R2"}}, "a\r\nb\rb\rb\rc\nd"},
			{"a\r\nb\rc\nd", []command.LineMark{{Line: 2, Text: "D2"}}, "a\r\nd"},
			{"a\r\nb\r", []command.LineMark{{Line: 3, Text: "D"}}, "a\r\nb"},
			{"a\nb\nc\nd", []command.LineMark{{Line: 3, Text: "MM"}, {Line: 4, Text: "MM"}, {Line: 1, Text: "B"}}, "c\nd\r\na\nb"},
		} {
			e, _ := testEditor(t, codec, trial.input)
			before := e.Document.Snapshot()
			if err := e.ExecuteLineCommands(t.Context(), before.Revision, trial.marks, 1, lineTestOptions()); err != nil {
				t.Fatal(codec, trial, err)
			}
			if editorText(t, e) != trial.want {
				t.Fatalf("%s %v: %q", codec, trial.marks, editorText(t, e))
			}
			if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil || editorText(t, e) != trial.input {
				t.Fatal("one undo", codec, err)
			}
		}
	}
}

// TestLineCommandsPreparedVisibilityFailure откатывает уже sealed текстовый draft.
func TestLineCommandsPreparedVisibilityFailure(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, "a\nb\nc\nd")
	before := e.Document.Snapshot()
	head := e.History.Reference()
	root := e.Root
	view := e.View.Snapshot()
	denied := errors.New("derived denied")
	aborts := 0
	opts := lineTestOptions()
	opts.PrepareVisibility = func(ctx context.Context, draft LineDraft, p *command.LinePlan) (func(context.Context) error, func(context.Context) error, error) {
		if draft.Root.ID() == root.ID() || draft.Revision != before.Revision+1 || !p.Mutates {
			t.Fatal("not prepared draft")
		}
		return nil, func(context.Context) error { aborts++; return nil }, denied
	}
	err := e.ExecuteLineCommands(t.Context(), before.Revision, []command.LineMark{{Line: 1, Text: "I"}, {Line: 4, Text: "X"}}, 1, opts)
	if !errors.Is(err, denied) || aborts != 1 || e.Root != root || e.Document.Snapshot() != before || e.History.Reference() != head || e.View.Snapshot() != view {
		t.Fatal("partial mixed batch", err, aborts)
	}
}

// TestLineCommandsHiddenRangeBeforeDraft не вызывает derived/Commit при скрытой source.
func TestLineCommandsHiddenRangeBeforeDraft(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, "a\nb\nc\nd")
	before := e.Document.Snapshot()
	root := e.Root
	hidden := errors.New("hidden")
	opts := lineTestOptions()
	opts.Visible = func(context.Context, command.LineRange) error { return hidden }
	if err := e.ExecuteLineCommands(t.Context(), before.Revision, []command.LineMark{{Line: 1, Text: "DD"}, {Line: 4, Text: "DD"}}, 1, opts); !errors.Is(err, hidden) {
		t.Fatal(err)
	}
	if e.Root != root || e.Document.Snapshot() != before {
		t.Fatal("hidden delta")
	}
}
