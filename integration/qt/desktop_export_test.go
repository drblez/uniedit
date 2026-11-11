//go:build integration

package qtprobe

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestClipboardCutWholeSelectionBeyondWorkingLimit задаёт предел рабочего объёма
// меньше выделения: вырезание не отклоняется, весь документ попадает в буфер
// обмена, документ становится пустым.
func TestClipboardCutWholeSelectionBeyondWorkingLimit(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "source.txt")
	data := bytes.Repeat([]byte("abcde"), 1<<20)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 16 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	if !putClipboard("old clipboard") {
		t.Fatal("clipboard")
	}
	time.Sleep(20 * time.Millisecond)
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CutAction, "Action")
	if !checkClipboard(string(data)) {
		t.Fatal("clipboard")
	}
	deadline := time.Now().Add(10 * time.Second)
	for !clipboardMatches() {
		if time.Now().After(deadline) {
			t.Fatal("в буфере обмена не весь вырезанный документ")
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.action(qt.SaveAction, "Action")
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) != 0 {
		t.Fatal("Cut не удалил выделенный текст", len(raw), err)
	}
	h.stop()
}
