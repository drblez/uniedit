//go:build integration

package qtprobe

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestFindCurrentDirtyRootNoWrapAndReplaceOneUndo проходит реальный Find/Replace
// диалог, видит буферные правки и не сохраняет пользовательский файл автоматически.
func TestFindCurrentDirtyRootNoWrapAndReplaceOneUndo(t *testing.T) {
	local := os.Getenv("UNIEDIT_TEST_LOCAL_DIR")
	base, err := os.MkdirTemp(local, "find-replace-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	path := filepath.Join(base, "find.txt")
	if err = os.WriteFile(path, []byte("aa first aa"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 64)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
	}()
	stopped := false
	defer func() {
		if !stopped {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(8 * time.Second):
				t.Error("drain")
			}
		}
	}()
	wait := func(kind string, action uint64) app.DesktopEvent {
		t.Helper()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" {
					t.Fatal("failure", e)
				}
				if e.Kind == kind && (action == 0 || e.Action == action) {
					return e
				}
			case <-timer.C:
				t.Fatal("timeout", kind)
			}
		}
	}
	wait("Opened", 0)
	if !sampleEditor() {
		t.Fatal("probe")
	}
	time.Sleep(20 * time.Millisecond)
	handle := editorHandle()
	if !typeCharacter(handle, 'X') {
		t.Fatal("type")
	}
	wait("Edited", 0)
	query := func(action uint64, pattern, replacement string) app.DesktopEvent {
		t.Helper()
		if !triggerAction(action) {
			t.Fatal("action")
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if !findDialog(pattern, replacement, true, false) {
				t.Fatal("dialog probe")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				return wait("Action", action)
			}
		}
		t.Fatal("нет диалога")
		return app.DesktopEvent{}
	}
	query(qt.FindAction, "first", "")
	if !sampleSelection(handle) {
		t.Fatal("sample")
	}
	time.Sleep(20 * time.Millisecond)
	a, b := selectionCoords()
	if a != 4 || b != 9 {
		t.Fatal("диапазон не из dirty root", a, b)
	}
	for i := 0; i < 2; i++ {
		if !triggerAction(qt.FindNextAction) {
			t.Fatal("next")
		}
		wait("Action", qt.FindNextAction)
		if !sampleSelection(handle) {
			t.Fatal("sample")
		}
		time.Sleep(20 * time.Millisecond)
		aa, bb := selectionCoords()
		if aa != a || bb != b {
			t.Fatal("скрытый wrap")
		}
	}
	before := query(qt.ReplaceAction, "aa", "ZZ")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "aa first aa" {
		t.Fatal("autosave", raw, err)
	}
	if !triggerAction(qt.UndoAction) {
		t.Fatal("undo")
	}
	undo := wait("Action", qt.UndoAction)
	if undo.Revision != before.Revision+1 {
		t.Fatal("revision")
	}
	if !triggerAction(qt.SaveAction) {
		t.Fatal("save")
	}
	wait("Action", qt.SaveAction)
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != "Xaa first aa" {
		t.Fatal("replace undo не одна группа", raw, err)
	}
	if !triggerAction(qt.RedoAction) {
		t.Fatal("redo")
	}
	wait("Action", qt.RedoAction)
	if !triggerAction(qt.SaveAction) {
		t.Fatal("save")
	}
	wait("Action", qt.SaveAction)
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != "XZZ first ZZ" {
		t.Fatal("replace", raw, err)
	}
	cancel()
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("drain")
	}
}
