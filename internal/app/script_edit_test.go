package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/scripting"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// TestLuaWholeSelectionUndoAndCodecs проверяет реальные root/history/codec границы.
func TestLuaWholeSelectionUndoAndCodecs(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251} {
		t.Run(string(encoding), func(t *testing.T) {
			original := "prefix Русский 🙂\r\n suffix"
			if encoding == document.CP1251 {
				original = "prefix Русский\r\n suffix"
			}
			e, _ := testEditor(t, encoding, original)
			before := e.Document.Snapshot()
			if err := e.RunLua(t.Context(), before.Revision, 1, []byte(`while true do local s=editor.read(); if s==nil then break end; editor.write(s) end`)); err != nil {
				t.Fatal(err)
			}
			if editorText(t, e) != original || e.Document.Snapshot().Revision != before.Revision+1 {
				t.Fatal("EOL/codec", editorText(t, e))
			}
			if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil {
				t.Fatal(err)
			}
			span, err := e.MapUTF8Range(t.Context(), 7, uint64(len(original)-7))
			if err != nil {
				t.Fatal(err)
			}
			state := e.View.Snapshot()
			state.Selection = view.Selection{Active: true, Range: span}
			if err = e.View.Apply(state.Revision, state); err != nil {
				t.Fatal(err)
			}
			if err = e.RunLua(t.Context(), e.Document.Snapshot().Revision, 2, []byte(`editor.write("замена\n")`)); err != nil {
				t.Fatal(err)
			}
			if got := editorText(t, e); got != "prefix замена\n suffix" {
				t.Fatal(got)
			}
			if err = e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil {
				t.Fatal(err)
			}
			if editorText(t, e) != original {
				t.Fatal("selection undo")
			}
			if err = e.StepHistory(t.Context(), e.Document.Snapshot().Revision, true); err != nil {
				t.Fatal(err)
			}
			if editorText(t, e) != "prefix замена\n suffix" {
				t.Fatal("redo")
			}
		})
	}
}

// TestLuaFailureCancelAndReadOnlyKeepRoot проверяет откат уже созданного add draft.
func TestLuaFailureCancelAndReadOnlyKeepRoot(t *testing.T) {
	for _, program := range []string{`editor.write("prefix"); error("private secret")`, `editor.write("prefix"); while true do end`, `editor.write("prefix");editor.structured("json","format")`, `editor.base64(false,false);editor.write("bad")`, `editor.base64(false,false);error("stop")`, `local = bad`} {
		t.Run(program[:min(20, len(program))], func(t *testing.T) {
			e, _ := testEditor(t, document.UTF8, "original\r\n")
			before := e.Document.Snapshot()
			root := e.Root
			history := e.History.Snapshot()
			if err := e.RunLua(t.Context(), before.Revision, 1, []byte(program)); err == nil {
				t.Fatal("wanted failure")
			}
			if e.Root != root || e.Document.Snapshot() != before || e.History.Snapshot() != history {
				t.Fatal("partial commit")
			}
		})
	}
	e, _ := testEditor(t, document.UTF8, strings.Repeat("x", 300000))
	s, err := newScriptEdit(t.Context(), e, e.Document.Snapshot().Revision, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	before := e.Document.Snapshot()
	root := e.Root
	s.beforeWrite = func(context.Context, document.DocRange) error { cancel(); return context.Canceled }
	if err = s.execute(ctx, []byte(`editor.write(editor.read())`), nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if e.Root != root || e.Document.Snapshot() != before {
		t.Fatal("cancel changed root")
	}
	e.Document.SetReadOnly(true)
	if err = e.RunLua(t.Context(), e.Document.Snapshot().Revision, 2, []byte(`editor.write("x")`)); !errors.Is(err, document.ErrReadOnly) {
		t.Fatal(err)
	}
}

// TestLuaBase64AtomicBinaryAndErrors проверяет Lua алгоритм через транзакцию Editor.
func TestLuaBase64AtomicBinaryAndErrors(t *testing.T) {
	original := "а\x00\r\n" + string([]byte{255, 254, 128})
	e, _ := testEditor(t, document.UTF8, original)
	for _, id := range []uint64{59, 60} {
		program, ok := scripting.Builtin(id)
		if !ok {
			t.Fatal(id)
		}
		if err := e.RunLua(t.Context(), e.Document.Snapshot().Revision, id, program); err != nil {
			t.Fatal(id, err)
		}
	}
	if got := editorText(t, e); got != original {
		t.Fatalf("binary: %x != %x", got, original)
	}
	bad, _ := testEditor(t, document.UTF8, strings.Repeat("YWJj", 20000)+"?")
	before := bad.Document.Snapshot()
	root := bad.Root
	history := bad.History.Snapshot()
	program, _ := scripting.Builtin(60)
	if err := bad.RunLua(t.Context(), before.Revision, 1, program); !errors.Is(err, scripting.ErrBase64) {
		t.Fatal(err)
	}
	if bad.Root != root || bad.Document.Snapshot() != before || bad.History.Snapshot() != history {
		t.Fatal("bad Base64 partial commit")
	}
}

// TestLuaStructuredPlanWaitsForSuccess проверяет отсутствие раннего форматирования.
func TestLuaStructuredPlanWaitsForSuccess(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, `{"x":1}`)
	s, err := newScriptEdit(t.Context(), e, e.Document.Snapshot().Revision, 1)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	if err = s.execute(t.Context(), []byte(`editor.structured("json","format");error("fail")`), func(scripting.Request) error { called = true; return nil }); !errors.Is(err, scripting.ErrScript) || called {
		t.Fatal(called, err)
	}
}

// TestLuaDeleteNoWriteAndEncodingFailure проверяет пустую замену и ошибку codec после write.
func TestLuaDeleteNoWriteAndEncodingFailure(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, "text\r\n")
	before := e.Document.Snapshot()
	root := e.Root
	if err := e.RunLua(t.Context(), before.Revision, 1, []byte(`local text=editor.read();assert(text~=nil)`)); err != nil || e.Root != root || e.Document.Snapshot() != before {
		t.Fatal("read changed root", err)
	}
	if err := e.RunLua(t.Context(), before.Revision, 2, []byte(`editor.write("")`)); err != nil {
		t.Fatal(err)
	}
	if editorText(t, e) != "" {
		t.Fatal("empty replacement")
	}
	if err := e.StepHistory(t.Context(), e.Document.Snapshot().Revision, false); err != nil {
		t.Fatal(err)
	}
	if editorText(t, e) != "text\r\n" {
		t.Fatal("delete undo")
	}
	cp, _ := testEditor(t, document.CP1251, "original")
	before = cp.Document.Snapshot()
	root = cp.Root
	if err := cp.RunLua(t.Context(), before.Revision, 1, []byte(`editor.write("prefix");editor.write("🙂")`)); err == nil || cp.Root != root || cp.Document.Snapshot() != before {
		t.Fatal("encoding partial write", err)
	}
}
