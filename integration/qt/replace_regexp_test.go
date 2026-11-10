//go:build integration

package qtprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktopRegexpReplacementGroupsAndOneUndo проверяет весь production путь:
// общий dialog → изолированный worker → captures → один root Commit → native
// projection → SafeSave UTF-16/BOM, Undo/Redo и отказ неизвестной группы.
func TestDesktopRegexpReplacementGroupsAndOneUndo(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "qt-regexp-replace-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	path := filepath.Join(base, "unicode.log")
	encode := func(text string) []byte {
		t.Helper()
		encoder, err := source.NewEncoder(document.UTF16BE, true)
		if err != nil {
			t.Fatal(err)
		}
		var data []byte
		emit := func(b []byte) error { data = append(data, b...); return nil }
		for offset := 0; offset < len(text); {
			end := min(len(text), offset+(64<<10))
			for end < len(text) && !utf8.RuneStart(text[end]) {
				end--
			}
			if err = encoder.Feed(t.Context(), []byte(text[offset:end]), false, emit); err != nil {
				t.Fatal(err)
			}
			offset = end
		}
		if err = encoder.Feed(t.Context(), nil, true, emit); err != nil {
			t.Fatal(err)
		}
		return data
	}
	original := "ERROR 12\r\nx ERROR\nERROR 3\r"
	originalRaw := encode(original)
	if err = os.WriteFile(path, originalRaw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 128)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{Startup: app.StartupOptions{Paths: []string{path}}, BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Observe: func(e app.DesktopEvent) { events <- e }})
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(8 * time.Second):
			t.Error("drain")
		}
	}()
	wait := func(kind string, action uint64) app.DesktopEvent {
		t.Helper()
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" && kind != "Failed" {
					t.Fatal(e)
				}
				if e.Kind == kind && (action == 0 || e.Action == action) {
					return e
				}
			case <-timer.C:
				t.Fatal("event", kind, action)
			}
		}
	}
	opened := wait("Opened", 0)
	replace := func(pattern, replacement string, regexp bool, fail bool) app.DesktopEvent {
		t.Helper()
		if !triggerAction(qt.ReplaceAction) {
			t.Fatal("replace action")
		}
		for deadline := time.Now().Add(4 * time.Second); ; {
			if !replaceDialog(pattern, replacement, regexp) {
				t.Fatal("dialog")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("replace dialog absent")
			}
		}
		kind := "Action"
		if fail {
			kind = "Failed"
		}
		return wait(kind, qt.ReplaceAction)
	}
	saveAndCheck := func(want []byte) {
		t.Helper()
		if !triggerAction(qt.SaveAction) {
			t.Fatal("save")
		}
		wait("Action", qt.SaveAction)
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, want) {
			t.Fatal("saved bytes", len(data), len(want), err)
		}
	}
	changed := "12:ERROR:$\r\nx :ERROR:$\n3:ERROR:$\r"
	replaced := replace(`(?P<word>ERROR)(?: (?P<value>\d+))?`, `${value}:$1:$$`, true, false)
	if replaced.Revision != opened.Revision+1 {
		t.Fatal("more than one root Commit", opened.Revision, replaced.Revision)
	}
	saveAndCheck(encode(changed))
	if !triggerAction(qt.UndoAction) {
		t.Fatal("undo")
	}
	wait("Action", qt.UndoAction)
	saveAndCheck(originalRaw)
	if !triggerAction(qt.RedoAction) {
		t.Fatal("redo")
	}
	wait("Action", qt.RedoAction)
	saveAndCheck(encode(changed))
	replace("ERROR", `${missing}`, true, true)
	saveAndCheck(encode(changed))
	// Literal режим сохраняет '$1', длинная вставка передаётся своим cursor.
	large := "🙂" + strings.Repeat("я", 150000) + "$1"
	// Отдельная измерительная проба T076/T138: частая смена fallback glyph runs.
	if os.Getenv("UNIEDIT_TEST_ALTERNATING_GLYPHS") == "1" {
		large = strings.Repeat("я🙂", 50000) + "$1"
	}
	if !watchStart() {
		t.Fatal("GUI heartbeat")
	}
	replace("ERROR", large, false, false)
	t.Log("maximum GUI gap after long replacement, ms", maxGuiGapMS())
	saveAndCheck(encode(strings.ReplaceAll(changed, "ERROR", large)))
	if !triggerAction(qt.UndoAction) {
		t.Fatal("large undo")
	}
	wait("Action", qt.UndoAction)
	saveAndCheck(encode(changed))
}

// TestWindowedRegexpReplaceIncludesUnshownLineTail начинает в Windowed, где оба
// ERROR находятся за загруженным горизонтальным фрагментом. Замена всего root
// и один Undo проверяются полным Save, без локальной подмены native текста.
func TestWindowedRegexpReplaceIncludesUnshownLineTail(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "windowed-regexp-")
	if err != nil {
		t.Fatal(err)
	}
	// Cleanup зарегистрирован до harness: сначала drain, затем удаление state.
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(base, "long.log")
	original := strings.Repeat(strings.Repeat("a", 300000)+"\n", 8) + "ERROR\r\nERROR\n"
	encode := func(text string) []byte {
		raw := make([]byte, 2+2*len(text))
		raw[0], raw[1] = 254, 255
		for i := range len(text) {
			if text[i] >= 128 {
				t.Fatal("ASCII oracle")
			}
			binary.BigEndian.PutUint16(raw[2+i*2:], uint16(text[i]))
		}
		return raw
	}
	raw := encode(original)
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}, MaxWorkingBytes: 96 << 20})
	opened := h.wait("Opened")
	if opened.Mode != document.EditWindowed {
		t.Fatal("fixture did not choose Windowed", opened)
	}
	if !triggerAction(qt.ReplaceAction) {
		t.Fatal("replace")
	}
	for deadline := time.Now().Add(4 * time.Second); ; {
		replaceDialog(`(?P<hit>ERROR)`, `${hit}-X`, true)
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dialog")
		}
	}
	replaced := h.wait("Action")
	if replaced.Action != qt.ReplaceAction || replaced.Revision != opened.Revision+1 {
		t.Fatal(replaced)
	}
	h.action(qt.SaveAction, "Action")
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, encode(strings.ReplaceAll(original, "ERROR", "ERROR-X"))) {
		t.Fatal("hidden tail not replaced", err)
	}
	h.action(qt.UndoAction, "Action")
	h.action(qt.SaveAction, "Action")
	data, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(data, raw) {
		t.Fatal("single undo", err)
	}
}
