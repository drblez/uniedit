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

// TestDesktopRestoresDirtyRootAndHistoryWithoutOverwritingExternalFile проверяет
// настоящий повторный запуск controller/State worker с тем же локальным state.
func TestDesktopRestoresDirtyRootAndHistoryWithoutOverwritingExternalFile(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "source.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Startup: app.StartupOptions{Paths: []string{path}}}
	for run := 0; run < 2; run++ {
		ctx, cancel := context.WithCancel(context.Background())
		events := make(chan app.DesktopEvent, 32)
		done := make(chan error, 1)
		options.Observe = func(e app.DesktopEvent) { events <- e }
		go func() { done <- app.RunDesktop(ctx, application, options) }()
		wait := func(kind string) {
			t.Helper()
			timer := time.NewTimer(15 * time.Second)
			defer timer.Stop()
			for {
				select {
				case e := <-events:
					if e.Kind == "ExternalChanged" {
						// Как в Notepad++: внешнее изменение при восстановлении
						// требует ответа. Cancel сохраняет dirty root и Undo.
						end := time.Now().Add(3 * time.Second)
						for time.Now().Before(end) {
							if !answerDialog(0, "") {
								t.Fatal("external dialog probe")
							}
							time.Sleep(10 * time.Millisecond)
							if dialogAnswered() {
								break
							}
						}
					}
					if e.Kind == "Failed" {
						t.Fatal("desktop failure", e)
					}
					if e.Kind == kind {
						return
					}
				case <-timer.C:
					cancel()
					t.Fatal("timeout", kind)
				}
			}
		}
		if run == 0 {
			wait("Opened")
			if !sampleEditor() {
				t.Fatal("probe")
			}
			time.Sleep(20 * time.Millisecond)
			if !typeCharacter(editorHandle(), 'x') {
				t.Fatal("type")
			}
			wait("Edited")
		} else {
			wait("Restored")
			if !triggerAction(qt.SelectAllAction) {
				t.Fatal("select")
			}
			wait("Action")
			if !triggerAction(qt.CopyAction) {
				t.Fatal("copy")
			}
			wait("Action")
			if !checkClipboard("xoriginal\n") {
				t.Fatal("clipboard probe")
			}
			time.Sleep(20 * time.Millisecond)
			if !clipboardMatches() {
				t.Fatal("dirty текст не восстановлен")
			}
			if !triggerAction(qt.UndoAction) {
				t.Fatal("undo")
			}
			wait("Action")
			if !triggerAction(qt.SelectAllAction) {
				t.Fatal("select")
			}
			wait("Action")
			if !triggerAction(qt.CopyAction) {
				t.Fatal("copy")
			}
			wait("Action")
			if !checkClipboard("original\n") {
				t.Fatal("clipboard probe")
			}
			time.Sleep(20 * time.Millisecond)
			if !clipboardMatches() {
				t.Fatal("общая история не восстановлена")
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != "external\n" {
				t.Fatal("источник перезаписан", raw, err)
			}
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("drain")
		}
		if run == 0 {
			if err := os.WriteFile(path, []byte("external\n"), 0600); err != nil {
				t.Fatal(err)
			}
			options.Startup.Paths = nil
		}
	}
}
