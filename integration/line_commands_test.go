//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestLineCommandsProtectedAtomicAndReadOnly использует настоящий State/WAL/worker.
func TestLineCommandsProtectedAtomicAndReadOnly(t *testing.T) {
	f := newRemoteMatchFixture(t)
	directory, err := f.pool.OpenStateRoot(f.ctx, filepath.Join(f.state, "line-commands"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: 1, Mode: document.Browse, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	e, err := app.PrepareEditor(f.ctx, doc, nil, app.RemoteEditStorage{Directory: directory, Pool: f.pool}, app.EditorOptions{Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	original := "a\nb\nc\nd\n"
	whole, err := e.WholeRange(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Replace(f.ctx, doc.Snapshot().Revision, whole, 1, func(emit func([]byte) error) error { return emit([]byte(original)) }); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		span, err := e.WholeRange(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err = e.StreamUTF8(f.ctx, span, func(p []byte) error { _, err := out.Write(p); return err }); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	opts := app.LineCommandOptions{Admit: func(ctx context.Context, n uint64) (func(), error) { return func() {}, ctx.Err() }, Space: func(ctx context.Context, n uint64) error { return ctx.Err() }}
	for _, trial := range []struct {
		marks []command.LineMark
		want  string
	}{
		{[]command.LineMark{{Line: 2, Text: "I2"}}, "a\nb\n\n\nc\nd\n"},
		{[]command.LineMark{{Line: 2, Text: "D2"}}, "a\nd\n"},
		{[]command.LineMark{{Line: 2, Text: "R2"}}, "a\nb\nb\nb\nc\nd\n"},
		{[]command.LineMark{{Line: 2, Text: "DD"}, {Line: 3, Text: "DD"}}, "a\nd\n"},
		{[]command.LineMark{{Line: 2, Text: "CC"}, {Line: 3, Text: "CC"}, {Line: 4, Text: "A"}}, "a\nb\nc\nd\nb\nc\n"},
		{[]command.LineMark{{Line: 2, Text: "MM"}, {Line: 3, Text: "MM"}, {Line: 4, Text: "A"}}, "a\nd\nb\nc\n"},
	} {
		before := doc.Snapshot()
		group, err := e.History.NextGroupID(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = e.ExecuteLineCommands(f.ctx, before.Revision, trial.marks, group, opts); err != nil {
			t.Fatal(trial.marks, err)
		}
		if read() != trial.want || doc.Snapshot().Revision != before.Revision+1 {
			t.Fatal(trial.marks, read())
		}
		if err = e.StepHistory(f.ctx, doc.Snapshot().Revision, false); err != nil || read() != original {
			t.Fatal("one undo", err, read())
		}
	}
	before, head, view := doc.Snapshot(), e.History.Reference(), e.View.Snapshot()
	if err = e.ExecuteLineCommands(f.ctx, before.Revision, []command.LineMark{{Line: 2, Text: "MM"}, {Line: 4, Text: "MM"}, {Line: 3, Text: "A"}}, 88, opts); err == nil {
		t.Fatal("invalid batch")
	}
	denied := errors.New("disk denied")
	limited := opts
	limited.Space = func(context.Context, uint64) error { return denied }
	if err = e.ExecuteLineCommands(f.ctx, before.Revision, []command.LineMark{{Line: 1, Text: "I1000000"}}, 88, limited); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	if doc.Snapshot() != before || e.History.Reference() != head || e.View.Snapshot() != view || read() != original {
		t.Fatal("partial invalid/resource")
	}
	if err = doc.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err = e.ExecuteLineCommands(f.ctx, before.Revision, []command.LineMark{{Line: 1, Text: "D"}}, 88, opts); !errors.Is(err, document.ErrReadOnly) {
		t.Fatal(err)
	}
	excluded := 0
	opts.PrepareVisibility = func(ctx context.Context, draft app.LineDraft, p *command.LinePlan) (func(context.Context) error, func(context.Context) error, error) {
		if draft.Root.ID() != e.Root.ID() || p.Mutates || len(p.Excluded) != 1 {
			t.Fatal("display-only draft")
		}
		return func(context.Context) error { excluded++; return nil }, func(context.Context) error { return nil }, nil
	}
	if err = e.ExecuteLineCommands(f.ctx, before.Revision, []command.LineMark{{Line: 2, Text: "XX"}, {Line: 4, Text: "XX"}}, 88, opts); err != nil || excluded != 1 {
		t.Fatal("readonly X", err, excluded)
	}
	if doc.Snapshot() != before || e.History.Reference() != head || read() != original {
		t.Fatal("display-only delta")
	}
}
