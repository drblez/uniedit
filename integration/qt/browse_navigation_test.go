//go:build integration

package qtprobe

import (
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGlobalNavigationAcrossWindows проверяет реальные меню/полосу Qt, переход
// за пределы окна и сохранение глобального Ctrl+A при независимой прокрутке.
func TestGlobalNavigationAcrossWindows(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "navigation.txt")
	original := strings.Repeat("ab\n", 700000)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 16 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if opened.Mode != document.EditWindowed {
		t.Fatal(opened)
	}
	if !triggerAction(qt.GoToLineAction) {
		t.Fatal("goto")
	}
	h.answer(1, "100001")
	at := h.wait("Action")
	if at.View.Cursor.Offset != 300000 || at.Revision != opened.Revision {
		t.Fatal("line", at)
	}
	selected := h.action(qt.SelectAllAction, "Action")
	if !selected.View.Selection.Active {
		t.Fatal(selected)
	}
	for _, value := range []uint64{500000, 1000000, 0} {
		if !globalScroll(value) {
			t.Fatal("scroll")
		}
		moved := h.wait("Action")
		if moved.View.Selection != selected.View.Selection || moved.View.Cursor != selected.View.Cursor || moved.Revision != opened.Revision {
			t.Fatal("selection lost", moved)
		}
		want := uint64(len(original)) * value / 1000000
		if moved.View.Viewport.Offset != want {
			t.Fatal("viewport", want, moved.View.Viewport)
		}
	}
	h.action(qt.CopyAction, "Action")
	if !checkClipboard(original) {
		t.Fatal("clipboard probe")
	}
	// Wait for the queued clipboard comparison on the GUI thread.
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("only window copied")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("file changed", err)
	}
}
