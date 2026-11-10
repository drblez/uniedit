//go:build integration

package qtprobe

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// sendCommand ожидает реальный Enter в command input, не вызывает Go dispatcher.
func sendCommand(t *testing.T, text string) {
	t.Helper()
	if !submitCommand(text) {
		t.Fatal("command queue")
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if commandSubmitted() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("command input not ready")
}

// TestCommandBarUsesSharedActions проверяет actual Enter→admission→parser→root:
// фильтры, uint64 LOCATE, hidden FIND, literal CHANGE ALL и одну undo-группу.
func TestCommandBarUsesSharedActions(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "commands.log")
	original := "head\nERROR disk\nnear\nERROR net\nend\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.CommandAction, "CommandVisibility")
	for _, text := range []string{`ONLY "ERROR"`, `CONTEXT 1`, `ONLY "disk"`, `EXCLUDE "near"`, `RESET EXCLUDED`, `COLS ON`, `COLS OFF`, `COLS`} {
		sendCommand(t, text)
		event := h.wait("CommandExecuted")
		if event.Revision != opened.Revision {
			t.Fatal("display command changed root", event)
		}
	}
	sendCommand(t, `ONLY "ERROR"`)
	h.wait("CommandExecuted")
	sendCommand(t, `FIND "near"`)
	found := h.wait("CommandExecuted")
	if found.View.FilterID != 0 || !found.View.Selection.Active || found.View.Selection.Range.Start.Offset != 16 {
		t.Fatal("hidden FIND", found)
	}
	sendCommand(t, `LOCATE 1`)
	h.wait("CommandExecuted")
	sendCommand(t, `CHANGE "ERROR" "WARN" ALL`)
	changed := h.wait("CommandExecuted")
	if changed.Revision <= opened.Revision {
		t.Fatal("no CHANGE", changed)
	}
	h.action(qt.UndoAction, "Action")
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard(original)
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("CHANGE ALL not one group")
	}
	sendCommand(t, `LOCATE 1`)
	h.wait("CommandExecuted")
	sendCommand(t, `CHANGE "ERROR" "X"`)
	h.wait("CommandExecuted")
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("head\nX disk\nnear\nERROR net\nend\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("CHANGE next scope")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("autosave", err)
	}
	h.action(qt.CommandAction, "CommandVisibility")
}

// commandFailure ожидает именно отказ; успешное выполнение ошибочной команды — сбой.
func commandFailure(t *testing.T, h *desktopHarness) app.DesktopEvent {
	t.Helper()
	for timer := time.NewTimer(30 * time.Second); ; {
		select {
		case e := <-h.events:
			if e.Kind == "CommandExecuted" {
				t.Fatal("invalid command executed", e)
			}
			if e.Kind == "Failed" {
				timer.Stop()
				return e
			}
		case <-timer.C:
			t.Fatal("missing command rejection")
			return app.DesktopEvent{}
		}
	}
}

// TestCommandBarRejectedAndReadOnly проверяет весь native путь отказа без правки.
func TestCommandBarRejectedAndReadOnly(t *testing.T) {
	for _, readonly := range []bool{false, true} {
		t.Run(map[bool]string{false: "editable", true: "readonly"}[readonly], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "readonly.log")
			original := "ERROR one\nERROR two\n"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}, ReadOnly: readonly}})
			opened := h.wait("Opened")
			h.action(qt.CommandAction, "CommandVisibility")
			defer h.action(qt.CommandAction, "CommandVisibility")
			commands := []string{`LOCATE 0`, `CONTEXT -1`, `COLS ON extra`, `CHANGE "ERROR" "X" ALL extra`, `LOCATE 18446744073709551615`}
			if readonly {
				commands = append(commands, `CHANGE "ERROR" "X" ALL`, `CHANGE "ERROR" "X"`)
			}
			for _, text := range commands {
				sendCommand(t, text)
				commandFailure(t, h)
				sendCommand(t, `COLS OFF`)
				e := h.wait("CommandExecuted")
				if e.Revision != opened.Revision {
					t.Fatal("rejection changed revision", e)
				}
			}
			h.action(qt.SelectAllAction, "Action")
			h.action(qt.CopyAction, "Action")
			checkClipboard(original)
			for i := 0; i < 100 && !clipboardMatches(); i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if !clipboardMatches() {
				t.Fatal("rejection changed bytes")
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != original {
				t.Fatal("autosave", err)
			}
		})
	}
}

// TestCommandBarLongLiteral передаёт >256 КиБ через admission/chunks без обрезки.
func TestCommandBarLongLiteral(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "long-command.log")
	if err := os.WriteFile(path, []byte("ordinary\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.CommandAction, "CommandVisibility")
	defer h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, `ONLY "`+strings.Repeat("Ж", 160000)+`"`)
	e := h.wait("CommandExecuted")
	if e.Revision != opened.Revision || e.SearchRows != 0 {
		t.Fatal(e)
	}
	sendCommand(t, `RESET EXCLUDED`)
	h.wait("CommandExecuted")
}

// TestCommandWindowedAllAndUndo проверяет hidden suffix всего root и одну группу.
func TestCommandWindowedAllAndUndo(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "windowed.log")
	original := strings.Repeat("a", 2500000) + "\nERROR one\nERROR two\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 96 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if opened.Mode != document.EditWindowed {
		t.Fatal("not Windowed", opened)
	}
	h.action(qt.CommandAction, "CommandVisibility")
	defer h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, `CHANGE "ERROR" "WARN" ALL`)
	e := h.wait("CommandExecuted")
	if e.Revision != opened.Revision+1 {
		t.Fatal(e)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("autosave", err)
	}
	h.action(qt.SaveAction, "Action")
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != strings.ReplaceAll(original, "ERROR", "WARN") {
		t.Fatal("hidden scope", err)
	}
	h.action(qt.UndoAction, "Action")
	h.action(qt.SaveAction, "Action")
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("single undo", err)
	}
}

// TestCommandF2Shortcut использует реальный Qt key event платформенного действия.
func TestCommandF2Shortcut(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "f2.txt")
	if err := os.WriteFile(path, []byte("first\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if !navigationKey(h.handle(), 0x01000031, 0) {
		t.Fatal("F2 queue")
	}
	h.wait("CommandVisibility")
	sendCommand(t, "LOCATE 2")
	e := h.wait("CommandExecuted")
	if e.Revision != opened.Revision {
		t.Fatal(e)
	}
	if !navigationKey(h.handle(), 0x01000031, 0) {
		t.Fatal("F2 queue")
	}
	h.wait("CommandVisibility")
}
