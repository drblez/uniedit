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

// structureUI выбирает настоящий node/кнопку; Go dispatcher напрямую не вызывается.
func structureUI(t *testing.T, row, mode int) {
	t.Helper()
	if !useStructure(row, mode) {
		t.Fatal("structure queue")
	}
	for i := 0; i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
		if structureDone() {
			return
		}
	}
	t.Fatal("structure UI missing")
}

// expectStructureRows проверяет размер текущей страницы Qt без чтения исходника.
func expectStructureRows(t *testing.T, want uint64) {
	t.Helper()
	for i := 0; i < 100; i++ {
		sampleStructure()
		time.Sleep(10 * time.Millisecond)
		if structureRows() == want {
			return
		}
	}
	t.Fatal("structure rows", structureRows(), want)
}

// expectPath проверяет полный clipboard пути, включая namespace/duplicate ordinal.
func expectPath(t *testing.T, want string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		checkClipboard(want)
		time.Sleep(10 * time.Millisecond)
		if clipboardMatches() {
			return
		}
	}
	t.Fatal("wrong structure path")
}

// TestStructureJSONLazyPathsNavigationAndStale подтверждает JSON дубли, исходные
// ranges текущей версии, cursor→tree и перестроение stale без новой записи истории.
func TestStructureJSONLazyPathsNavigationAndStale(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "tree.json")
	original := `{"a":1,"a":{"x":[true,null]},"z":"Ж"}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.JSONTreeAction, "StructureReady")
	expectStructureRows(t, 3)
	structureUI(t, 1, 0)
	event := h.wait("StructureAction")
	if event.Revision != opened.Revision || !event.View.Selection.Active || event.View.Selection.Range.Start.Offset != 11 {
		t.Fatal("node range", event)
	}
	structureUI(t, 1, 2)
	h.wait("StructureAction")
	expectPath(t, `$["a"]#2`)
	structureUI(t, 1, 1)
	h.wait("StructureAction")
	expectStructureRows(t, 1)
	structureUI(t, 0, 0)
	h.wait("StructureAction")
	structureUI(t, 0, 2)
	h.wait("StructureAction")
	expectPath(t, `$["a"]#2["x"]#1`)
	h.action(qt.StructureCursorAction, "StructureReady")
	h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, `CHANGE "Ж" "Z" ALL`)
	changed := h.wait("CommandExecuted")
	// Действие по дереву прежней версии перестраивает его по текущему тексту
	// вместо отказа и не создаёт записи истории.
	structureUI(t, 0, 0)
	rebuilt := h.wait("StructureReady")
	if rebuilt.Revision != changed.Revision {
		t.Fatal("stale changed document", rebuilt)
	}
	expectStructureRows(t, 3)
	h.action(qt.UndoAction, "Action")
	copiedText(t, h, original)
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("tree autosave", err)
	}
}

// TestStructureXMLXPathSharedRoot проверяет реальный namespace query worker,
// дерево/text/path и scalar clipboard; результат не изменяет bytes/Undo.
func TestStructureXMLXPathSharedRoot(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "tree.xml")
	original := `<r xmlns:p="urn:x"><p:a q="1">one</p:a><p:a q="2">two</p:a></r>`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.XMLTreeAction, "StructureReady")
	expectStructureRows(t, 1)
	structureUI(t, 0, 0)
	h.wait("StructureAction")
	structureUI(t, 0, 1)
	h.wait("StructureAction")
	expectStructureRows(t, 2)
	structureUI(t, 1, 0)
	h.wait("StructureAction")
	structureUI(t, 1, 2)
	h.wait("StructureAction")
	expectPath(t, "/Q{}r[1]/Q{urn%3Ax}a[2]")
	for _, trial := range []struct {
		expression string
		rows       uint64
		copy       string
	}{{`//p:a[@q='2']`, 1, "/Q{}r[1]/Q{urn%3Ax}a[2]"}, {`count(//p:a)`, 1, "2"}} {
		if !triggerAction(qt.XPathAction) {
			t.Fatal("XPath")
		}
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
			if !replaceDialog(trial.expression, `{"p":"urn:x"}`, false) {
				t.Fatal("XPath query")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				break
			}
		}
		event := h.wait("StructureReady")
		if event.Revision != opened.Revision {
			t.Fatal("XPath delta", event)
		}
		expectStructureRows(t, trial.rows)
		structureUI(t, 0, 0)
		if trial.expression[0] != 'c' {
			h.wait("StructureAction")
		}
		structureUI(t, 0, 2)
		h.wait("StructureAction")
		expectPath(t, trial.copy)
	}
	copiedText(t, h, original)
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("XPath autosave", err)
	}
}

// TestStructureWindowedAndBrowse проверяет весь snapshot за пределами текущей
// страницы и точный shared Copy scalar; дерево не ограничено native окном.
func TestStructureWindowedAndBrowse(t *testing.T) {
	for _, browse := range []bool{false, true} {
		t.Run(map[bool]string{false: "Windowed", true: "Browse"}[browse], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "large.json")
			original := `{"a":"` + strings.Repeat("x", 2500000) + `","a":1}`
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 32 << 20, Startup: app.StartupOptions{Paths: []string{path}, Browse: browse}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			opened := h.wait(kind)
			if !browse && opened.Mode != document.EditWindowed {
				t.Fatal("not Windowed", opened)
			}
			h.action(qt.JSONTreeAction, "StructureReady")
			expectStructureRows(t, 2)
			structureUI(t, 1, 0)
			event := h.wait("StructureAction")
			if event.Revision != opened.Revision || !event.View.Selection.Active {
				t.Fatal(event)
			}
			h.action(qt.CopyAction, "Action")
			expectPath(t, "1")
			structureUI(t, 1, 2)
			h.wait("StructureAction")
			expectPath(t, `$["a"]#2`)
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != original {
				t.Fatal("tree changed source", err)
			}
		})
	}
}

// TestXPathBeyondWorkingLimitPreservesRoot проверяет, что предел рабочего объёма
// меньше оценки graph не отклоняет XPath: выдача строится, текст не меняется.
func TestXPathBeyondWorkingLimitPreservesRoot(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "resource.xml")
	original := "<r><a>" + strings.Repeat("x", 100000) + "</a></r>"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 32 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	h.action(qt.XMLTreeAction, "StructureReady")
	if !triggerAction(qt.XPathAction) {
		t.Fatal("XPath")
	}
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		replaceDialog("//*", `{}`, false)
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			break
		}
	}
	event := h.wait("StructureReady")
	if event.Revision != opened.Revision {
		t.Fatal(event)
	}
	expectStructureRows(t, 2)
	copiedText(t, h, original)
}

// TestStructureCancelKeepsText отменяет реальный parse после подтверждённого
// прогресса, не создаёт root/history и сохраняет чтение/копирование полного текста.
func TestStructureCancelKeepsText(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "cancel-tree.json")
	original := `{"a":"` + strings.Repeat("x", 8<<20) + `"}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 32 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if !triggerAction(qt.JSONTreeAction) {
		t.Fatal("tree")
	}
	h.wait("StructureProgress")
	cancelStarted := time.Now()
	if !triggerAction(qt.CancelAction) {
		t.Fatal("cancel")
	}
	event := h.wait("Cancelled")
	h.wait("Cancelled")
	t.Logf("structure_cancel_s=%.6f", time.Since(cancelStarted).Seconds())
	if time.Since(cancelStarted) > time.Second {
		t.Fatal("late tree cancellation")
	}
	if event.Revision != opened.Revision {
		t.Fatal("cancel delta")
	}
	// Следующее действие после восстановления производного owner не использует
	// отменённый ctx; проверяем доступность обычной навигации, исходник побайтно.
	h.action(qt.SelectAllAction, "Action")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("cancel source", err)
	}
}
