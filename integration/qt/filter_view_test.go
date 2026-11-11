//go:build integration

package qtprobe

import (
	"bytes"
	"crypto/sha256"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// filterQuery нажимает реальное меню и кнопку admitted literal диалога.
func beginFilterQuery(t *testing.T, h *desktopHarness, action uint64, pattern string) {
	t.Helper()
	if !triggerAction(action) {
		t.Fatal("filter action")
	}
	accepted := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if !searchDialog(pattern, 1, true, false, "") {
			t.Fatal("query")
		}
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			accepted = true
			break
		}
	}
	if !accepted {
		t.Fatal("filter dialog unanswered")
	}
}

// filterQuery ожидает полный terminal исход настоящего GUI фильтра.
func filterQuery(t *testing.T, h *desktopHarness, action uint64, pattern string) app.DesktopEvent {
	t.Helper()
	beginFilterQuery(t, h, action, pattern)
	return h.wait("FilterApplied")
}

// TestFilterEmptyAndResetRetainsNativeBuffer проверяет пустой вид, исходный
// Scintilla Document и побайтную неизменность файла через настоящий dispatcher.
func TestFilterEmptyAndResetRetainsNativeBuffer(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "filter.log")
	original := []byte("head\nERROR disk\nnear\nERROR net\nend\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	sampleEditor()
	time.Sleep(30 * time.Millisecond)
	handle := editorHandle()
	sampleNativeDocument(handle)
	time.Sleep(30 * time.Millisecond)
	pointer := nativeDocument()
	if pointer == 0 {
		t.Fatal("native document")
	}
	filtered := filterQuery(t, h, qt.OnlyAction, "ABSENT")
	if filtered.SearchRows != 0 || filtered.Revision != opened.Revision {
		t.Fatal(filtered)
	}
	sampleNativeDocument(handle)
	time.Sleep(30 * time.Millisecond)
	if nativeDocument() != pointer {
		t.Fatal("original buffer replaced")
	}
	reset := h.action(qt.ResetFilterAction, "FilterApplied")
	if reset.Revision != opened.Revision {
		t.Fatal(reset)
	}
	sampleEditor()
	time.Sleep(30 * time.Millisecond)
	if editorHandle() != handle {
		t.Fatal("reset handle")
	}
	sampleNativeDocument(handle)
	time.Sleep(30 * time.Millisecond)
	if nativeDocument() != pointer {
		t.Fatal("reset document")
	}
	raw, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(raw) != sha256.Sum256(original) {
		t.Fatal("source changed", err)
	}
}

// TestFilterCloseTabLeavesNoStaleView проверяет, что вкладка с активным фильтром
// закрывается: после закрытия вкладок нет, а действие меню не уходит от имени
// закрытого документа и не завершается отказом.
func TestFilterCloseTabLeavesNoStaleView(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "close.log")
	if err := os.WriteFile(path, []byte("head\nERROR disk\nnear\nERROR net\nend\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	filterQuery(t, h, qt.OnlyAction, "ERROR")
	if !triggerAction(qt.CloseTabAction) {
		t.Fatal("close")
	}
	h.wait("Closed")
	sampleTabs()
	time.Sleep(50 * time.Millisecond)
	if tabCount() != 0 {
		t.Fatal("вкладка закрытого документа осталась", tabCount())
	}
	triggerAction(qt.ExcludeAction)
	deadline := time.After(time.Second)
	for {
		select {
		case e := <-h.events:
			if e.Kind == "Failed" {
				t.Fatal("действие закрытого документа", e)
			}
		case <-deadline:
			return
		}
	}
}

// TestFilterGUIIntersectionContextExclusionAndCopy проверяет все действия одной
// цепочки на исходном root; копирование не включает hidden строки, а замена
// глобального выделения раскрывает их и выполняется без записи на диск.
func TestFilterGUIIntersectionContextExclusionAndCopy(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "filter.log")
	original := []byte("head\nERROR disk\nnear\nERROR net\nend\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if event := filterQuery(t, h, qt.OnlyAction, "ERROR"); event.SearchRows != 2 {
		t.Fatal(event)
	}
	if !triggerAction(qt.ContextAction) {
		t.Fatal("context")
	}
	h.answer(1, "1")
	if event := h.wait("FilterApplied"); event.SearchRows != 5 {
		t.Fatal(event)
	}
	if event := filterQuery(t, h, qt.OnlyAction, "disk"); event.SearchRows != 3 {
		t.Fatal(event)
	}
	if event := filterQuery(t, h, qt.ExcludeAction, "near"); event.SearchRows != 2 {
		t.Fatal(event)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	if !checkClipboard("head\nERROR disk\n") {
		t.Fatal("clipboard probe")
	}
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("hidden bytes copied")
	}
	if !putClipboard("REPLACEMENT") {
		t.Fatal("clipboard")
	}
	time.Sleep(25 * time.Millisecond)
	if !triggerAction(qt.PasteAction) {
		t.Fatal("paste")
	}
	// Правка диапазона со скрытыми строками раскрывает их и выполняется над всем
	// диапазоном: выделение всего документа заменяется целиком, фильтр снимается.
	edited := h.wait("Edited")
	if edited.Revision <= opened.Revision || edited.View.FilterID != 0 {
		t.Fatal("hidden edit not revealed", edited)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("REPLACEMENT")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("hidden range not replaced")
	}
	raw, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(raw) != sha256.Sum256(original) {
		t.Fatal("disk changed", err)
	}
}

// TestFilterLocateHiddenRevealsOriginalView проверяет uint64 исходные line IDs,
// visible LOCATE и раскрытие скрытого текста без смены root/revision.
func TestFilterLocateHiddenRevealsOriginalView(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "locate.log")
	if err := os.WriteFile(path, []byte("head\nERROR disk\nnear\nERROR net\nend\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	filterQuery(t, h, qt.OnlyAction, "ERROR")
	triggerAction(qt.GoToLineAction)
	h.answer(1, "4")
	located := h.wait("Action")
	if located.View.Cursor.Offset != 21 || located.View.FilterID == 0 || located.Revision != opened.Revision {
		t.Fatal(located)
	}
	triggerAction(qt.GoToLineAction)
	h.answer(1, "3")
	revealed := h.wait("Action")
	if revealed.View.Cursor.Offset != 16 || revealed.View.FilterID != 0 || revealed.Revision != opened.Revision {
		t.Fatal(revealed)
	}
}

// TestFilterVisibleEditRebuildsManualExclusions проверяет атомарную правку
// видимой строки и rebuild по новой revision с сохранённым manual исключением.
func TestFilterVisibleEditRebuildsManualExclusions(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "edit.log")
	original := "head\nERROR disk\nnear\nERROR net\nend\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	filterQuery(t, h, qt.OnlyAction, "ERROR")
	triggerAction(qt.ContextAction)
	h.answer(1, "1")
	h.wait("FilterApplied")
	filterQuery(t, h, qt.ExcludeAction, "near")
	triggerAction(qt.GoToLineAction)
	h.answer(1, "2")
	h.wait("Action")
	if !typeCharacter(h.handle(), 'x') {
		t.Fatal("type")
	}
	edited := h.wait("Edited")
	if edited.Revision <= opened.Revision || edited.View.FilterID == 0 {
		t.Fatal("filter not rebuilt", edited)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("head\nxERROR disk\nERROR net\nend\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("manual exclusion lost after edit")
	}
	undone := h.action(qt.UndoAction, "Action")
	if undone.View.FilterID == 0 {
		t.Fatal("undo dropped filter", undone)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("head\nERROR disk\nERROR net\nend\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("undo changed manual exclusion")
	}
	redone := h.action(qt.RedoAction, "Action")
	if redone.View.FilterID == 0 {
		t.Fatal("redo dropped filter", redone)
	}
	h.action(qt.ResetFilterAction, "FilterApplied")
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("head\nxERROR disk\nnear\nERROR net\nend\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("edited root lost")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("unexpected autosave", err)
	}
}

// TestFilterSourceBrowseCopyAndReset проверяет тот же pipeline без автономной
// Edit base/WAL: фильтрация не вынуждает подготавливать редактирование.
func TestFilterSourceBrowseCopyAndReset(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "browse.log")
	original := "head\nERROR one\nhidden\nERROR two\nend\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	opened := h.wait("BrowseOpened")
	filtered := filterQuery(t, h, qt.OnlyAction, "ERROR")
	if filtered.SearchRows != 2 || filtered.Revision != opened.Revision {
		t.Fatal(filtered)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("ERROR one\nERROR two\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("Browse hidden bytes copied")
	}
	reset := h.action(qt.ResetFilterAction, "FilterApplied")
	if reset.Revision != opened.Revision {
		t.Fatal(reset)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard(original)
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("Browse reset lost text")
	}
}

// TestFilterLongLineGlobalEdges проверяет End/Home и следующий Left в строке,
// превышающей native окно. Hidden отсутствие EOL не превращается в усечение.
func TestFilterLongLineGlobalEdges(t *testing.T) {
	for _, browse := range []bool{false, true} {
		name := "edit"
		if browse {
			name = "browse"
		}
		t.Run(name, func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "long.log")
			original := strings.Repeat("x", 2<<20) + "ERROR"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: browse, Paths: []string{path}}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			h.wait(kind)
			filterQuery(t, h, qt.OnlyAction, "ERROR")
			if !navigationKey(h.handle(), 0x01000011, 0) {
				t.Fatal("End")
			}
			end := h.wait("Action")
			if end.View.Cursor.Offset != uint64(len(original)) {
				t.Fatal("window end", end.View.Cursor)
			}
			if !navigationKey(h.handle(), 0x01000012, 0) {
				t.Fatal("Left")
			}
			left := h.wait("Action")
			if left.View.Cursor.Offset != uint64(len(original)-1) {
				t.Fatal("Left", left.View.Cursor)
			}
			if !navigationKey(h.handle(), 0x01000010, 0) {
				t.Fatal("Home")
			}
			home := h.wait("Action")
			if home.View.Cursor.Offset != 0 {
				t.Fatal("window Home", home.View.Cursor)
			}
		})
	}
}

// TestFilterPrepareEditPreservesView переносит условия и manual IDs с SourceRoot
// на автономную базу, сохраняя контрольную сумму/отсутствие autosave.
func TestFilterPrepareEditPreservesView(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "prepare.log")
	original := "head\nERROR one\nhidden\nERROR two\nend\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	filterQuery(t, h, qt.OnlyAction, "ERROR")
	converted := h.action(qt.PrepareEditAction, "Action")
	if converted.View.FilterID == 0 {
		t.Fatal("filter lost", converted)
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	checkClipboard("ERROR one\nERROR two\n")
	for i := 0; i < 100 && !clipboardMatches(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !clipboardMatches() {
		t.Fatal("converted view changed")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("autosave", err)
	}
}

// TestFilterRecreatedProjectionKeepsDistinctUndoGroups проверяет смену native
// handle между вводами: повторный local seq=1 не объединяет разные правки.
func TestFilterRecreatedProjectionKeepsDistinctUndoGroups(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "groups.log")
	if err := os.WriteFile(path, []byte("ERROR\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	typeCharacter(h.handle(), 'z')
	h.wait("Edited")
	filterQuery(t, h, qt.OnlyAction, "ERROR")
	for _, value := range []byte{'x', 'y'} {
		if !typeCharacter(h.handle(), value) {
			t.Fatal("type")
		}
		edited := h.wait("Edited")
		if !sampleSelection(h.handle()) {
			t.Fatal("cursor probe")
		}
		time.Sleep(20 * time.Millisecond)
		_, caret := selectionCoords()
		if caret != uint64(value-'x'+1) {
			t.Fatal("cursor jumped after rebuild", caret, edited.View.Cursor)
		}
	}
	for _, expected := range []string{"xzERROR\n", "zERROR\n", "ERROR\n"} {
		undone := h.action(qt.UndoAction, "Action")
		if undone.View.FilterID == 0 {
			t.Fatal("filter lost")
		}
		h.action(qt.SelectAllAction, "Action")
		h.action(qt.CopyAction, "Action")
		checkClipboard(expected)
		for i := 0; i < 100 && !clipboardMatches(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if !clipboardMatches() {
			t.Fatal("merged history group", expected)
		}
	}
}

// TestFilterStylesFollowOriginalSpans проверяет baseline роли по обе стороны
// hidden gaps в Full→filtered Windowed и Source Browse, включая UTF-16 BOM.
func TestFilterStylesFollowOriginalSpans(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE} {
		for _, browse := range []bool{false, true} {
			name := string(encoding) + "-edit"
			if browse {
				name = string(encoding) + "-browse"
			}
			t.Run(name, func(t *testing.T) {
				base := localDesktopDir(t)
				path := filepath.Join(base, "roles.jsonl")
				text := "{\"hidden\":42}\n{\"keep\":73}\n{\"hidden\":18}\n{\"keep\":91}\n"
				encoder, err := source.NewEncoder(encoding, encoding == document.UTF16LE)
				if err != nil {
					t.Fatal(err)
				}
				var raw bytes.Buffer
				if err = encoder.Feed(t.Context(), []byte(text), true, func(p []byte) error { _, e := raw.Write(p); return e }); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, raw.Bytes(), 0600); err != nil {
					t.Fatal(err)
				}
				h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: browse, Paths: []string{path}}})
				opened := "Opened"
				if browse {
					opened = "BrowseOpened"
				}
				h.waitKinds(opened, "Styled")
				beginFilterQuery(t, h, qt.OnlyAction, "keep")
				h.waitKinds("FilterApplied", "StyledCached")
				handle := h.handle()
				for _, offset := range []uint64{8, 20} {
					if !sampleStyle(handle, offset) {
						t.Fatal("sample")
					}
					time.Sleep(30 * time.Millisecond)
					if sampledStyle() != uint64(highlight.Number) {
						t.Fatal("hidden gap shifted roles", offset, sampledStyle())
					}
				}
			})
		}
	}
}
