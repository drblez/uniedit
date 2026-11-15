//go:build integration

package qtprobe

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// sendLine вводит mark в реальный gutter, ожидая обновления bounded viewport.
func sendLine(t *testing.T, line uint64, text string, submit bool) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if !markLine(line, text, submit) {
			t.Fatal("line UI queue")
		}
		time.Sleep(20 * time.Millisecond)
		if lineFieldMarked() {
			return
		}
	}
	t.Fatal("source line field not available", line)
}

// copiedText проверяет полный shared clipboard, не локальный native fragment.
func copiedText(t *testing.T, h *desktopHarness, want string) {
	t.Helper()
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard(want)
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("full clipboard oracle")
	}
}

// TestLineGutterAllFormsOneUndo выполняет реальные поля/Enter на всём общем root.
func TestLineGutterAllFormsOneUndo(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "lines.txt")
	original := "a\nb\nc\nd\ne\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	h.action(qt.LineCommandsAction, "LineCommandsVisibility")
	for _, trial := range []struct {
		marks []struct {
			line uint64
			text string
		}
		want string
	}{
		{[]struct {
			line uint64
			text string
		}{{2, "I2"}}, "a\nb\n\n\nc\nd\ne\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "D2"}}, "a\nd\ne\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "R2"}}, "a\nb\nb\nb\nc\nd\ne\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "DD"}, {4, "DD"}}, "a\ne\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "CC"}, {3, "CC"}, {5, "A"}}, "a\nb\nc\nd\ne\nb\nc\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "MM"}, {3, "MM"}, {5, "A"}}, "a\nd\ne\nb\nc\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "C2"}, {5, "A"}}, "a\nb\nc\nd\ne\nb\nc\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "M2"}, {5, "A"}}, "a\nd\ne\nb\nc\n"},
		{[]struct {
			line uint64
			text string
		}{{2, "RR"}, {3, "RR"}}, "a\nb\nc\nb\nc\nd\ne\n"},
	} {
		for i, m := range trial.marks {
			sendLine(t, m.line, m.text, i == len(trial.marks)-1)
		}
		h.wait("LineCommandsApplied")
		copiedText(t, h, trial.want)
		h.action(qt.UndoAction, "Action")
		copiedText(t, h, original)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("line autosave", err)
	}
}

// TestLineGutterMixedVisibilityPrepared проверяет X+I и перенос IDs через Undo/Redo.
func TestLineGutterMixedVisibilityPrepared(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "mixed.txt")
	original := "a\nb\nc\nd\ne\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.LineCommandsAction, "LineCommandsVisibility")
	sendLine(t, 2, "I", false)
	sendLine(t, 4, "X", true)
	event := h.wait("LineCommandsApplied")
	if event.Revision != opened.Revision+1 || event.View.FilterID == 0 {
		t.Fatal("mixed atomic", event)
	}
	copiedText(t, h, "a\nb\n\nc\ne\n")
	h.action(qt.UndoAction, "Action")
	copiedText(t, h, "a\nb\nc\ne\n")
	h.action(qt.RedoAction, "Action")
	copiedText(t, h, "a\nb\n\nc\ne\n")
	h.action(qt.ResetFilterAction, "FilterApplied")
	copiedText(t, h, "a\nb\n\nc\nd\ne\n")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("mixed autosave", err)
	}
}

// TestLineGutterReadOnlyAndRejectedBatch проверяет X/XX и отсутствие частичных правок.
func TestLineGutterReadOnlyAndRejectedBatch(t *testing.T) {
	for _, browse := range []bool{false, true} {
		t.Run(map[bool]string{false: "ReadOnly", true: "Browse"}[browse], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "readonly.txt")
			original := "a\nb\nc\nd\ne\n"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}, ReadOnly: true, Browse: browse}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			opened := h.wait(kind)
			h.action(qt.LineCommandsAction, "LineCommandsVisibility")
			sendLine(t, 2, "D", true)
			rejected := commandFailure(t, h)
			if rejected.Revision != opened.Revision {
				t.Fatal("readonly delta")
			}
			// Явная замена ошибочного поля; Enter применяет весь текущий набор.
			sendLine(t, 2, "XX", false)
			sendLine(t, 4, "XX", true)
			event := h.wait("LineCommandsApplied")
			if event.Revision != opened.Revision {
				t.Fatal("visibility delta")
			}
			copiedText(t, h, "a\ne\n")
			h.action(qt.ResetFilterAction, "FilterApplied")
			copiedText(t, h, original)
			sendLine(t, 2, "X3", true)
			if event = h.wait("LineCommandsApplied"); event.Revision != opened.Revision {
				t.Fatal("скрытие строк изменило документ", event)
			}
			copiedText(t, h, "a\ne\n")
			h.action(qt.ResetFilterAction, "FilterApplied")
		})
	}
}

// TestLineGutterGlobalWindowTransitions проверяет source IDs за пределами
// текущей страницы, весь Save и две независимые undo-группы Full→Windowed→Full.
func TestLineGutterGlobalWindowTransitions(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "windows.txt")
	original := "a\nb"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 32 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	if e := h.wait("Opened"); e.Mode != document.EditFull {
		t.Fatal(e)
	}
	h.action(qt.LineCommandsAction, "LineCommandsVisibility")
	sendLine(t, 1, "I600000", true)
	if e := h.wait("LineCommandsApplied"); e.View.Projection != view.Windowed {
		t.Fatal("not Windowed", e)
	}
	h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, "LOCATE 600002")
	h.wait("CommandExecuted")
	sendLine(t, 600002, "R2", true)
	h.wait("LineCommandsApplied")
	want := "a\n" + strings.Repeat("\n", 600000) + "b\nb\nb"
	h.action(qt.SaveAction, "Action")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want {
		t.Fatal("global Save", len(raw), err)
	}
	sendCommand(t, "LOCATE 2")
	h.wait("CommandExecuted")
	sendLine(t, 2, "DD", false)
	sendCommand(t, "LOCATE 600001")
	h.wait("CommandExecuted")
	sendLine(t, 600001, "DD", true)
	if e := h.wait("LineCommandsApplied"); e.View.Projection != view.Full {
		t.Fatal("cross-window DD", e)
	}
	copiedText(t, h, "a\nb\nb\nb")
	h.action(qt.SaveAction, "Action")
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != "a\nb\nb\nb" {
		t.Fatal("range Save", err)
	}
	if e := h.action(qt.UndoAction, "Action"); e.View.Projection != view.Windowed {
		t.Fatal("undo DD", e)
	}
	if e := h.action(qt.UndoAction, "Action"); e.View.Projection != view.Windowed {
		t.Fatal("undo R", e)
	}
	if e := h.action(qt.UndoAction, "Action"); e.View.Projection != view.Full {
		t.Fatal("undo I", e)
	}
	copiedText(t, h, original)
	h.action(qt.SaveAction, "Action")
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("undo Save", err)
	}
}
