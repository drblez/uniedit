//go:build integration

package qtprobe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktopFullWindowedFullKeepsGlobalSelectionAndHistory задаёт ограничение
// дополнительного RAM peak 16 МиБ, а не порог файла. Один и тот же root проходит
// Full→Windowed→Full, Ctrl+A/Copy охватывает невидимые страницы, undo сохраняется.
func TestDesktopFullWindowedFullKeepsGlobalSelectionAndHistory(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "modes.txt")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 128)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), MaxWorkingBytes: 16 << 20, Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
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
	wait := func(kind string) app.DesktopEvent {
		t.Helper()
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" {
					t.Fatal("failure", e)
				}
				if e.Kind == kind {
					return e
				}
			case <-timer.C:
				t.Fatal("нет события", kind)
			}
		}
	}
	if e := wait("Opened"); e.Mode != document.EditFull {
		t.Fatal(e)
	}
	large := strings.Repeat("ab\n", 700000)
	if !putClipboard(large) {
		t.Fatal("clipboard")
	}
	time.Sleep(20 * time.Millisecond)
	if !triggerAction(qt.PasteAction) {
		t.Fatal("paste")
	}
	if e := wait("Edited"); e.Mode != document.EditWindowed {
		t.Fatal("нет Windowed", e)
	}
	run := func(action uint64) app.DesktopEvent {
		t.Helper()
		if !triggerAction(action) {
			t.Fatal("action")
		}
		return wait("Action")
	}
	run(qt.SelectAllAction)
	run(qt.CopyAction)
	if !checkClipboard(large) {
		t.Fatal("clipboard")
	}
	time.Sleep(20 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("скопировано только окно")
	}
	if !sampleEditor() {
		t.Fatal("sample")
	}
	time.Sleep(20 * time.Millisecond)
	if !typeCharacter(editorHandle(), 'Z') {
		t.Fatal("type")
	}
	if e := wait("Edited"); e.Mode != document.EditFull {
		t.Fatal("нет возврата Full", e)
	}
	if e := run(qt.UndoAction); e.Mode != document.EditWindowed {
		t.Fatal("undo root lost", e)
	}
	if e := run(qt.UndoAction); e.Mode != document.EditFull {
		t.Fatal("paste не одна группа", e)
	}
	if e := run(qt.RedoAction); e.Mode != document.EditWindowed {
		t.Fatal("redo", e)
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
