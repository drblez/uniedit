//go:build integration

package qtprobe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// encodedFixture кодирует весь небольшой oracle с настоящим codec приложения.
func encodedFixture(t *testing.T, format document.Format, text string) []byte {
	t.Helper()
	encoder, err := source.NewEncoder(format.Encoding, format.BOM)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if err = encoder.Feed(context.Background(), []byte(text), true, func(p []byte) error { _, err := raw.Write(p); return err }); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

// TestDesktopEncodingBOMAndMixedEOLRoundTrip проходит native диалог кодировки,
// открытие/IME/Save/Undo/Save во всех codec и с каждым первым видом окончания.
func TestDesktopEncodingBOMAndMixedEOLRoundTrip(t *testing.T) {
	for _, fixture := range []struct {
		encoding document.Encoding
		bom      bool
		choice   uint64
		text     string
	}{
		{document.UTF8, false, 1, "я🙂"}, {document.UTF8, true, 2, "я🙂"}, {document.UTF16LE, true, 3, "я🙂"}, {document.UTF16BE, true, 4, "я🙂"},
		{document.CP1251, false, 5, "я"}, {document.CP1252, false, 6, "é"}, {document.KOI8R, false, 7, "я"}, {document.CP866, false, 8, "я"},
	} {
		for _, ending := range []struct {
			eol  document.EOL
			text string
		}{{document.LF, "\n"}, {document.CRLF, "\r\n"}, {document.CR, "\r"}} {
			t.Run(string(fixture.encoding)+"/"+string(ending.eol)+map[bool]string{true: "/BOM"}[fixture.bom], func(t *testing.T) {
				base := localDesktopDir(t)
				path := filepath.Join(base, "format.txt")
				format := document.Format{Encoding: fixture.encoding, BOM: fixture.bom, InsertionEOL: ending.eol}
				text := fixture.text + ending.text + "A\r\nB\rC\n"
				original := encodedFixture(t, format, text)
				if err := os.WriteFile(path, original, 0600); err != nil {
					t.Fatal(err)
				}
				options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
				if fixture.choice <= 4 {
					options.Startup.Paths = []string{path}
				}
				h := startDesktop(t, options)
				if fixture.choice > 4 {
					time.Sleep(100 * time.Millisecond)
					if !triggerAction(qt.OpenEncodingAction) {
						t.Fatal("encoding")
					}
					h.answer(fixture.choice, "")
					h.wait("OpenEncoding")
					h.answer(1, path)
				}
				h.wait("Opened")
				check := func(want []byte) {
					t.Helper()
					raw, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(raw, want) {
						t.Fatalf("roundtrip mismatch: %x != %x, %v", raw, want, err)
					}
				}
				h.action(qt.SaveAction, "Action")
				check(original)
				if !commitIME(h.handle(), "X\n") {
					t.Fatal("IME")
				}
				h.wait("Edited")
				h.action(qt.SaveAction, "Action")
				check(encodedFixture(t, format, "X"+ending.text+text))
				h.action(qt.UndoAction, "Action")
				h.action(qt.SaveAction, "Action")
				check(original)
				h.stop()
			})
		}
	}
}

// digestStream сверяет весь файл потоком, без полной RAM-копии.
func digestStream(t *testing.T, path, prefix string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	h := sha256.New()
	_, _ = h.Write([]byte(prefix))
	if _, err = io.CopyBuffer(h, file, make([]byte, 256<<10)); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TestDesktopLargeRootAcceptance использует подготовленную отдельную копию
// fixture. Размер определяется входом сценария; код приложения не содержит quota.
func TestDesktopLargeRootAcceptance(t *testing.T) {
	path, original := os.Getenv("UNIEDIT_EDITOR_INPUT"), os.Getenv("UNIEDIT_EDITOR_ORIGINAL")
	if path == "" || original == "" {
		t.Skip("запускается scripts/scenarios/editor.py для каждого контрольного объёма")
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(path)
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 32 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	h.timeout = 45 * time.Minute
	if !watchStart() {
		t.Fatal("watch")
	}
	started := time.Now()
	h.wait("BrowseReady")
	opened := h.wait("Opened")
	openTime := time.Since(started)
	if opened.Mode != document.EditWindowed {
		t.Fatal("контрольный RAM бюджет должен выбирать Windowed", opened)
	}
	if !typeCharacter(h.handle(), 'X') {
		t.Fatal("type")
	}
	edited := h.wait("Edited")
	if !shortcut(h.handle(), 'A') {
		t.Fatal("Ctrl+A")
	}
	selected := h.wait("Action")
	if !selected.View.Selection.Active || selected.View.Cursor.Offset != uint64(stat.Size()) {
		t.Fatal("не глобальное выделение", selected)
	}
	started = time.Now()
	if !shortcut(h.handle(), 'S') {
		t.Fatal("Ctrl+S")
	}
	h.wait("Action")
	saveTime := time.Since(started)
	actual := digestStream(t, path, "")
	expected := os.Getenv("UNIEDIT_EDITOR_EXPECTED_SHA256")
	if expected == "" {
		expected = digestStream(t, original, "X")
	}
	if decoded, err := hex.DecodeString(expected); err != nil || len(decoded) != sha256.Size {
		t.Fatal("неверный независимый oracle SHA-256")
	}
	if actual != expected {
		t.Fatal("Save не содержит весь изменённый root", actual, expected)
	}
	undone := h.action(qt.UndoAction, "Action")
	redone := h.action(qt.RedoAction, "Action")
	if undone.Revision <= edited.Revision || redone.Revision <= undone.Revision {
		t.Fatal("нет общей истории", edited, undone, redone)
	}
	gap, beats := maxGuiGapMS(), heartbeats()
	if beats < 100 || gap > 1000 {
		t.Fatal("GUI heartbeat", gap, beats)
	}
	h.stop()
	data, _ := json.Marshal(map[string]any{"fixture_bytes": stat.Size(), "saved_bytes": stat.Size() + 1, "saved_sha256": actual, "open_ms": float64(openTime) / float64(time.Millisecond), "save_ms": float64(saveTime) / float64(time.Millisecond), "ui_max_gap_ms": gap, "ui_heartbeats": beats, "mode": opened.Mode})
	t.Log("UNIEDIT_EDITOR_METRICS=" + string(data))
}

// TestDesktopProjectionRefusalKeepsBrowseAndRetries проверяет ресурсный отказ
// скрытого редактора: одна вкладка Browse остаётся, новый бюджет допускает Edit.
func TestDesktopProjectionRefusalKeepsBrowseAndRetries(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "resource.txt")
	original := strings.Repeat("original\n", 128<<10)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	updates := make(chan uint64, 1)
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 8 << 20, BudgetUpdates: updates, Startup: app.StartupOptions{Paths: []string{path}}})
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	refused := false
	for !refused {
		select {
		case e := <-h.events:
			refused = e.Kind == "Failed"
		case <-timer.C:
			t.Fatal("нет ресурсного отказа")
		}
	}
	if !sampleTabs() {
		t.Fatal("tabs")
	}
	time.Sleep(20 * time.Millisecond)
	if tabCount() != 1 {
		t.Fatal("Browse потерян или дублирован", tabCount())
	}
	updates <- 32 << 20
	h.wait("Projection")
	if !typeCharacter(h.handle(), 'z') {
		t.Fatal("type after resource retry")
	}
	h.wait("Edited")
	h.action(qt.SaveAction, "Action")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "z"+original {
		t.Fatal("retry save", err)
	}
	h.stop()
}
