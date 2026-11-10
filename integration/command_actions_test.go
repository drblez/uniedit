//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestCommandCommonActionsFullRootAndRejectedInput использует настоящий protected
// Editor/worker: CHANGE ALL включает hidden текст, один Undo возвращает весь root;
// неверная форма и ReadOnly не изменяют bytes/view/history.
func TestCommandCommonActionsFullRootAndRejectedInput(t *testing.T) {
	f := newRemoteMatchFixture(t)
	directory, err := f.pool.OpenStateRoot(f.ctx, filepath.Join(f.state, "commands"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: 1, Mode: document.Browse, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	editor, err := app.PrepareEditor(f.ctx, doc, nil, app.RemoteEditStorage{Directory: directory, Pool: f.pool}, app.EditorOptions{Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	text := "ERROR visible\nERROR hidden\n"
	whole, err := editor.WholeRange(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = editor.Replace(f.ctx, doc.Snapshot().Revision, whole, 1, func(emit func([]byte) error) error { return emit([]byte(text)) }); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(t.TempDir(), "original.log")
	if err = os.WriteFile(disk, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	state := editor.View.Snapshot()
	state.FilterID = 7
	if err = editor.View.Apply(state.Revision, state); err != nil {
		t.Fatal(err)
	}
	called := 0
	actions := app.CommandActions{Change: func(ctx context.Context, old, replacement string, all bool) error {
		called++
		if !all {
			t.Fatal("wrong form")
		}
		group, err := editor.History.NextGroupID(ctx)
		if err != nil {
			return err
		}
		return editor.ReplaceAll(ctx, doc.Snapshot().Revision, search.Request{Pattern: old, CaseSensitive: true}, replacement, group)
	}}
	// GUI и command вызывают один callback с теми же literal параметрами.
	parsed, err := command.Parse(f.ctx, `CHANGE "ERROR" "WARN" ALL`, func(context.Context, uint64) (func(), error) { return func() {}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = app.ExecuteCommand(f.ctx, parsed, actions); err != nil || called != 1 {
		t.Fatal(called, err)
	}
	read := func() string {
		t.Helper()
		span, e := editor.WholeRange(f.ctx)
		if e != nil {
			t.Fatal(e)
		}
		var out bytes.Buffer
		if e = editor.StreamUTF8(f.ctx, span, func(p []byte) error { _, e := out.Write(p); return e }); e != nil {
			t.Fatal(e)
		}
		return out.String()
	}
	if read() != "WARN visible\nWARN hidden\n" {
		t.Fatal("hidden scope omitted", read())
	}
	if err = editor.StepHistory(f.ctx, doc.Snapshot().Revision, false); err != nil || read() != text {
		t.Fatal("not one group", err, read())
	}
	if err = doc.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	before, head, viewBefore := doc.Snapshot(), editor.History.Reference(), editor.View.Snapshot()
	if err = app.ExecuteCommand(f.ctx, parsed, actions); !errors.Is(err, document.ErrReadOnly) {
		t.Fatal(err)
	}
	if doc.Snapshot() != before || editor.History.Reference() != head || editor.View.Snapshot() != viewBefore || read() != text {
		t.Fatal("readonly changed model")
	}
	calledBefore := called
	if err = app.ExecuteCommand(f.ctx, command.Command{Kind: command.Change, Pattern: "", All: true}, actions); !errors.Is(err, command.ErrSyntax) || called != calledBefore {
		t.Fatal("invalid dispatched", err)
	}
	raw, err := os.ReadFile(disk)
	if err != nil || string(raw) != text {
		t.Fatal("autosave", err)
	}
}
