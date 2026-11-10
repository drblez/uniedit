//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// jsonQuery вводит буквальный запрос в настоящий admitted структурный диалог.
func jsonQuery(t *testing.T, h *desktopHarness, action uint64, pattern string) app.DesktopEvent {
	t.Helper()
	if !triggerAction(action) {
		t.Fatal("JSON query action")
	}
	for deadline := time.Now().Add(4 * time.Second); ; {
		searchDialog(pattern, 1, true, false, "")
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("JSON query dialog")
		}
	}
	return h.wait("JSONFound")
}

// TestJSONNativeFormatValidateQueryUndo проверяет полный root, роли и no autosave.
func TestJSONNativeFormatValidateQueryUndo(t *testing.T) {
	for _, windowed := range []bool{false, true} {
		t.Run(map[bool]string{false: "Full", true: "Windowed"}[windowed], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "data.json")
			input := `{"key":"value","key":9007199254740993123456789,"payload":"` + map[bool]string{false: "a", true: strings.Repeat("a", 2500000)}[windowed] + `"}`
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
			if windowed {
				options.MaxWorkingBytes = 96 << 20
			}
			h := startDesktop(t, options)
			opened := h.wait("Opened")
			if windowed && opened.Mode != document.EditWindowed {
				t.Fatal("not Windowed", opened)
			}
			checked := h.action(qt.JSONValidateAction, "JSONChecked")
			if checked.Revision != opened.Revision {
				t.Fatal("validate changed root")
			}
			key := jsonQuery(t, h, qt.JSONKeysAction, "key")
			if !key.View.Selection.Active || key.View.Selection.Range.Start.Offset != 1 {
				t.Fatal("key", key)
			}
			value := jsonQuery(t, h, qt.JSONValuesAction, "value")
			if !value.View.Selection.Active || value.View.Selection.Range.Start.Offset != 7 {
				t.Fatal("value", value)
			}
			changed := h.action(qt.JSONFormatAction, "JSONFormatted")
			if changed.Revision != opened.Revision+1 {
				t.Fatal("format revision", changed)
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != input {
				t.Fatal("autosave", err)
			}
			h.action(qt.SaveAction, "Action")
			raw, err = os.ReadFile(path)
			if err != nil || !strings.HasPrefix(string(raw), "{\n  \"key\": \"value\",\n  \"key\": 9007199254740993123456789,") {
				t.Fatal("lossy format", err)
			}
			h.action(qt.UndoAction, "Action")
			h.action(qt.SaveAction, "Action")
			raw, err = os.ReadFile(path)
			if err != nil || string(raw) != input {
				t.Fatal("one undo", err)
			}
		})
	}
}

// TestJSONLPhysicalErrorAndAtomicFormat проверяет ошибку строки 3 без публикации draft.
func TestJSONLPhysicalErrorAndAtomicFormat(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "bad.jsonl")
	input := "\n\n{\"x\":}\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	for _, action := range []uint64{qt.JSONLValidateAction, qt.JSONLFormatAction} {
		if !triggerAction(action) {
			t.Fatal("JSONL action")
		}
		event := commandFailure(t, h)
		if event.StructuredLine != 3 || event.StructuredColumn != 6 || event.StructuredOffset != 7 {
			t.Fatal("physical coordinates", event)
		}
		if event.Revision != opened.Revision {
			t.Fatal("partial format", event)
		}
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard(input)
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("partial bytes")
	}
}

// TestJSONFoldUsesOriginalLines проверяет display-only fold в Edit и SourceBrowse.
func TestJSONFoldUsesOriginalLines(t *testing.T) {
	for _, browse := range []bool{false, true} {
		t.Run(map[bool]string{false: "Edit", true: "Browse"}[browse], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "fold.json")
			input := "{\n  \"a\": 1,\n  \"b\": [2,3]\n}\n"
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}, Browse: browse}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			opened := h.wait(kind)
			folded := h.action(qt.FoldBlockAction, "JSONFolded")
			if folded.Revision != opened.Revision || folded.View.FilterID == 0 && !browse {
				t.Fatal("fold changed root", folded)
			}
			h.action(qt.UnfoldAllAction, "JSONChecked")
			h.action(qt.SelectAllAction, "Action")
			h.action(qt.CopyAction, "Action")
			checkClipboard(input)
			for i := 0; i < 100 && !clipboardMatches(); i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if !clipboardMatches() {
				t.Fatal("unfold text")
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != input {
				t.Fatal("fold saved", err)
			}
		})
	}
}

// TestJSONLNativeOneRecordPerLine сохраняет исходный порядок и одну Undo группу.
func TestJSONLNativeOneRecordPerLine(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "records.jsonl")
	input := "\n\n{ \"a\" : 123456789012345678901234567890, \"a\" : 2 }\r\n\n[ 1, 2 ]\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.JSONLValidateAction, "JSONChecked")
	e := h.action(qt.JSONLFormatAction, "JSONFormatted")
	if e.Revision != opened.Revision+1 {
		t.Fatal(e)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("{\"a\":123456789012345678901234567890,\"a\":2}\n[1,2]\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("JSONL format")
	}
	h.action(qt.UndoAction, "Action")
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard(input)
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("JSONL undo")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != input {
		t.Fatal("autosave", err)
	}
}

// TestJSONCancelBeforeCommit отменяет реально записываемый большой draft из GUI.
func TestJSONCancelBeforeCommit(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "cancel.json")
	input := `{"payload":"` + strings.Repeat("a", 8<<20) + `"}`
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 96 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if !triggerAction(qt.JSONFormatAction) {
		t.Fatal("format")
	}
	h.wait("StructuredProgress")
	started := time.Now()
	if !triggerAction(qt.CancelAction) {
		t.Fatal("cancel")
	}
	// Контур явно отличает пользовательскую отмену от Failed: сначала
	// terminal исход formatter, затем ACK отдельного Cancel action.
	event := h.wait("Cancelled")
	if event.Action != qt.JSONFormatAction || event.Revision != opened.Revision {
		t.Fatal("wrong terminal", event)
	}
	h.wait("Cancelled")
	if time.Since(started) > time.Second {
		t.Fatal("late/partial cancellation", event)
	}
	checked := h.action(qt.JSONValidateAction, "JSONChecked")
	if checked.Revision != opened.Revision {
		t.Fatal("cancel committed root", checked)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != input {
		t.Fatal("cancel saved bytes", err)
	}
}
