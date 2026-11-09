//go:build integration

package qtprobe

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime/pprof"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktopEditsWholeRootAndSavesTwice проходит настоящий Qt→Go→State Save,
// общий undo, Ctrl+A и повторную запись собственного нового inode на Btrfs.
func TestDesktopEditsWholeRootAndSavesTwice(t *testing.T) {
	local := os.Getenv("UNIEDIT_TEST_LOCAL_DIR")
	if !filepath.IsAbs(local) {
		t.Fatal("UNIEDIT_TEST_LOCAL_DIR должен указывать на локальную FS")
	}
	base, err := os.MkdirTemp(local, "desktop-edit-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	path := filepath.Join(base, "текст.txt")
	original := []byte("A🙂\r\nB\n")
	if err = os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 32)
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
				t.Error("desktop не завершился")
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
					t.Fatal("ошибка desktop", e)
				}
				if e.Kind == kind && (action == 0 || e.Action == action) {
					return e
				}
			case err := <-done:
				stopped = true
				t.Fatal("desktop завершился", err)
			case <-timer.C:
				_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
				t.Fatal("нет события", kind, action)
			}
		}
	}
	wait("Opened", 0)
	handle := uint64(0)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !sampleEditor() {
			t.Fatal("probe")
		}
		time.Sleep(10 * time.Millisecond)
		handle = editorHandle()
		if handle != 0 {
			break
		}
	}
	if handle == 0 {
		t.Fatal("нет редактора")
	}
	if !typeCharacter(handle, 'x') {
		t.Fatal("ввод")
	}
	wait("Edited", 0)
	run := func(action uint64) {
		t.Helper()
		if !triggerAction(action) {
			t.Fatal("action")
		}
		wait("Action", action)
	}
	run(qt.SaveAction)
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, append([]byte("x"), original...)) {
		t.Fatal("первый Save", raw, err)
	}
	run(qt.SelectAllAction)
	if !typeCharacter(handle, 'Z') {
		t.Fatal("ввод")
	}
	wait("Edited", 0)
	run(qt.SaveAction)
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != "Z" {
		t.Fatal("второй Save", raw, err)
	}
	run(qt.UndoAction)
	run(qt.UndoAction)
	run(qt.SaveAction)
	raw, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, original) {
		t.Fatal("общий undo", raw, err)
	}

	target := filepath.Join(base, "копия.txt")
	if !triggerAction(qt.SaveAsAction) {
		t.Fatal("save as")
	}
	answer := func(choice uint64, text string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if !answerDialog(choice, text) {
				t.Fatal("dialog probe")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				return
			}
		}
		t.Fatal("диалог не появился")
	}
	answer(1, target)
	wait("Action", qt.SaveAsAction)
	raw, err = os.ReadFile(target)
	if err != nil || !bytes.Equal(raw, original) {
		t.Fatal("Save As", raw, err)
	}
	// Existing Save As подтверждается отдельно и не должен перезаписать прежний source.
	external := filepath.Join(base, "existing.txt")
	if err = os.WriteFile(external, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	if !typeCharacter(handle, 'q') {
		t.Fatal("type")
	}
	wait("Edited", 0)
	if !triggerAction(qt.SaveAsAction) {
		t.Fatal("save as")
	}
	answer(1, external)
	answer(3, "")
	wait("Action", qt.SaveAsAction)
	raw, err = os.ReadFile(external)
	if err != nil || bytes.Equal(raw, []byte("external")) {
		t.Fatal("Save As overwrite", raw, err)
	}
	raw, err = os.ReadFile(target)
	if err != nil || !bytes.Equal(raw, original) {
		t.Fatal("перезаписан прежний source", raw, err)
	}
	cancel()
	select {
	case err = <-done:
		stopped = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("drain")
	}
}
