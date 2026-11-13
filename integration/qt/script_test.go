//go:build integration

package qtprobe

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// luaFileAction выбирает собственный Lua-файл через настоящую неблокирующую панель.
func luaFileAction(t *testing.T, h *desktopHarness, path string) {
	t.Helper()
	if !triggerAction(qt.RunScriptAction) {
		t.Fatal("Lua menu")
	}
	for until := time.Now().Add(5 * time.Second); ; {
		if !answerDialog(1, path) {
			t.Fatal("Lua picker")
		}
		time.Sleep(10 * time.Millisecond)
		if dialogAnswered() {
			break
		}
		if time.Now().After(until) {
			t.Fatal("Lua picker not answered")
		}
	}
	h.wait("ScriptExecuted")
}

// luaSaved проверяет точные bytes после явного Save, не через native проекцию.
func luaSaved(t *testing.T, h *desktopHarness, path, want string) {
	t.Helper()
	h.action(qt.SaveAction, "Action")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("saved bytes mismatch: len=%d want=%d err=%v", len(data), len(want), err)
	}
}

// TestLuaNativeBase64SelectionAndUndo проверяет меню, snapshot выделения и одну историю.
func TestLuaNativeBase64SelectionAndUndo(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "data.txt")
	word := "Русский\r\n"
	original := "prefix " + word + " suffix"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	if !positionView(h.handle(), 7, uint64(7+len(word)), 0, 0) {
		t.Fatal("selection")
	}
	h.action(qt.Base64EncodeAction, "ScriptExecuted")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original {
		t.Fatal("autosave", err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(word))
	want := "prefix " + encoded + " suffix"
	luaSaved(t, h, path, want)
	h.action(qt.UndoAction, "Action")
	luaSaved(t, h, path, original)
	h.action(qt.RedoAction, "Action")
	luaSaved(t, h, path, want)
	if !positionView(h.handle(), 7, uint64(7+len(encoded)), 0, 0) {
		t.Fatal("encoded selection")
	}
	h.action(qt.Base64DecodeAction, "ScriptExecuted")
	luaSaved(t, h, path, original)
	// Без выделения преобразуется весь логический root.
	if !positionView(h.handle(), 0, 0, 0, 0) {
		t.Fatal("cursor")
	}
	h.action(qt.Base64URLEncodeAction, "ScriptExecuted")
	luaSaved(t, h, path, base64.URLEncoding.EncodeToString([]byte(original)))
	if !positionView(h.handle(), 0, 0, 0, 0) {
		t.Fatal("cursor")
	}
	h.action(qt.Base64URLDecodeAction, "ScriptExecuted")
	luaSaved(t, h, path, original)
}

// TestLuaNativeFileRunAndUndo проверяет чтение скрипта worker и сам editor API.
func TestLuaNativeFileRunAndUndo(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "data.txt")
	script := filepath.Join(base, "мой скрипт.lua")
	original := "abc\r\nРусский\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	program := "\xef\xbb\xbf-- UTF-8 BOM\nwhile true do local s=editor.read();if s==nil then break end;editor.write((s:gsub(\"[a-z]\",function(c)return string.char(c:byte()-32)end))) end"
	if err := os.WriteFile(script, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	luaFileAction(t, h, script)
	luaSaved(t, h, path, "ABC\r\nРусский\n")
	h.action(qt.UndoAction, "Action")
	luaSaved(t, h, path, original)
}

// TestLuaNativeWindowedWholeRoot проверяет отсутствие ограничения видимым окном.
func TestLuaNativeWindowedWholeRoot(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "windowed.txt")
	original := strings.Repeat("строка\n", 300000)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 96 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if opened.Mode != document.EditWindowed {
		t.Fatal("fixture must be Windowed")
	}
	h.action(qt.Base64EncodeAction, "ScriptExecuted")
	luaSaved(t, h, path, base64.StdEncoding.EncodeToString([]byte(original)))
	h.action(qt.UndoAction, "Action")
	luaSaved(t, h, path, original)
}
