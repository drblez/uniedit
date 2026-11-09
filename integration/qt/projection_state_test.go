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
)

// TestProjectionBudgetChangePreservesLogicalState меняет только RAM бюджет,
// проверяя тот же root/revision/history/cursor/selection/viewport через оба режима.
func TestProjectionBudgetChangePreservesLogicalState(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "projection.txt")
	text := strings.Repeat(strings.Repeat("a", 2000)+"\n", 2000)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan uint64, 1)
	events := make(chan app.DesktopEvent, 32)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), BudgetUpdates: updates, Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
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
		timer := time.NewTimer(15 * time.Second)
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
				t.Fatal("timeout", kind)
			}
		}
	}
	opened := wait("Opened")
	if opened.Mode != document.EditFull {
		t.Fatal(opened)
	}
	if !sampleEditor() {
		t.Fatal("sample")
	}
	time.Sleep(20 * time.Millisecond)
	if !positionView(editorHandle(), 10, 100, 5, 4) {
		t.Fatal("position")
	}
	time.Sleep(20 * time.Millisecond)
	updates <- 16 << 20
	windowed := wait("Projection")
	if windowed.Mode != document.EditWindowed {
		t.Fatal(windowed)
	}
	if windowed.Revision != opened.Revision || windowed.View.RootID != opened.View.RootID || windowed.View.Cursor.Offset != 100 || !windowed.View.Selection.Active || windowed.View.Selection.Range.Start.Offset != 10 || windowed.View.Selection.Range.End.Offset != 100 || windowed.View.Viewport.Offset != 10005 || windowed.XOffset != 4 {
		t.Fatal("логическое состояние изменилось", windowed)
	}
	updates <- 0
	full := wait("Projection")
	if full.Mode != document.EditFull {
		t.Fatal(full)
	}
	want, got := windowed.View, full.View
	want.Projection = got.Projection
	if want != got || full.Revision != opened.Revision || full.XOffset != 4 {
		t.Fatal("состояние не вернулось", windowed, full)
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
