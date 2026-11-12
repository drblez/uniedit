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

// wrapState ждёт согласованный снимок GUI после layout, не обращаясь к QObject из Go.
func wrapState(t *testing.T, width int) [7]uint64 {
	t.Helper()
	token := uint64(time.Now().UnixNano())
	if !sampleWrap(token, width) {
		t.Fatal("wrap sample")
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if wrapField(0) == token {
			var state [7]uint64
			for i := range state {
				state[i] = wrapField(i)
			}
			return state
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("нет wrap sample")
	return [7]uint64{}
}

// wrapNavigation ждёт завершения Browse-клавиши, пропуская progress без номера действия.
func wrapNavigation(h *desktopHarness) app.DesktopEvent {
	previous := h.timeout
	defer func() { h.timeout = previous }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.timeout = time.Until(deadline)
		if h.timeout <= 0 {
			h.t.Fatal("нет завершения клавиши за 5 секунд")
		}
		event := h.wait("Browsed")
		if event.Action == qt.NavigateAction {
			return event
		}
	}
}

// TestWordWrapFullAndBrowse проверяет настоящее меню, visual Down, resize,
// фильтр/RESET и Copy без вставки LF в исходную кириллицу/emoji.
// t владеет синтетическими файлами и изолированным сеансом; ошибки завершают тест.
func TestWordWrapFullAndBrowse(t *testing.T) {
	for _, browse := range []bool{false, true} {
		t.Run(map[bool]string{false: "Full", true: "Browse"}[browse], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "wrap.txt")
			text := "keep " + strings.Repeat("Русский🙂 текст ", 80) + "\nskip\nkeep конец\n"
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), LogPath: filepath.Join(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "reports", "wrap-"+map[bool]string{false: "full", true: "browse"}[browse]), Startup: app.StartupOptions{Browse: browse, Paths: []string{path}}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			opened := h.wait(kind)
			event := h.action(qt.WrapAction, "WrapChanged")
			if event.Revision != opened.Revision {
				t.Fatal("wrap edited root", event)
			}
			wrapState(t, 650)
			time.Sleep(30 * time.Millisecond)
			narrow := wrapState(t, 0)
			if narrow[2] != 2 || narrow[3] != uint64(len(text)) || narrow[4] < 2 || narrow[5] != 4 {
				t.Fatal("wrap layout", narrow)
			}
			if !navigationKey(narrow[1], 0x01000015, 0) {
				t.Fatal("Down")
			}
			if browse {
				moved := wrapNavigation(h)
				if moved.View.Cursor.Offset == 0 || moved.View.Cursor.Offset >= uint64(strings.IndexByte(text, '\n')) {
					t.Fatal("Down not visual", moved)
				}
			} else {
				sampleSelection(narrow[1])
				time.Sleep(20 * time.Millisecond)
				_, caret := selectionCoords()
				if caret == 0 || caret >= uint64(strings.IndexByte(text, '\n')) {
					t.Fatal("Full Down not visual", caret)
				}
			}
			wrapState(t, 1100)
			time.Sleep(30 * time.Millisecond)
			wide := wrapState(t, 0)
			if wide[4] >= narrow[4] {
				t.Fatal("resize did not reflow", narrow, wide)
			}
			filterQuery(t, h, qt.OnlyAction, "keep")
			if got := wrapState(t, 0); got[2] != 2 {
				t.Fatal("filter lost wrap", got)
			}
			h.action(qt.ResetFilterAction, "FilterApplied")
			if got := wrapState(t, 0); got[2] != 2 || got[3] != uint64(len(text)) {
				t.Fatal("RESET lost wrap/text", got)
			}
			copiedText(t, h, text)
			h.action(qt.WrapAction, "WrapChanged")
			if got := wrapState(t, 0); got[2] != 0 {
				t.Fatal("disable", got)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != text {
				t.Fatal("file changed", err)
			}
			h.stop()
		})
	}
}

// TestWordWrapPerTabAndWindowed проверяет независимость вкладок и bounded
// проекцию длинной строки, затем Save/Undo после правки без визуальных LF.
// t получает численные измерения; пользовательские файлы не читаются и не меняются.
func TestWordWrapPerTabAndWindowed(t *testing.T) {
	base := localDesktopDir(t)
	first, second := filepath.Join(base, "large.txt"), filepath.Join(base, "small.txt")
	text := strings.Repeat("ж🙂", 180000)
	if err := os.WriteFile(first, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{first, second}}})
	h.wait("Opened")
	h.wait("Opened")
	switchTab := func(index int) {
		t.Helper()
		token := uint64(time.Now().UnixNano())
		if !tabScrollProbe(token, index, 0) {
			t.Fatal("tab")
		}
		for end := time.Now().Add(time.Second); time.Now().Before(end); {
			if uiProbeFinished() == token {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("tab pending: callback_started=%v", uiProbeFinished() == token|(uint64(1)<<63))
	}
	switchTab(0)
	event := h.action(qt.WrapAction, "WrapChanged")
	if event.Mode != document.EditWindowed {
		t.Fatal("large wrapped root not bounded", event)
	}
	state := wrapState(t, 650)
	if state[2] != 2 || state[3] > 256<<10 || state[5] != 1 {
		t.Fatal("bounded single line", state)
	}
	t.Logf("WRAP_WINDOW source_bytes=%d projection_bytes=%d toggle_ms=%.3f", len(text), state[3], float64(event.Duration)/float64(time.Millisecond))
	// При достижении конца resident страницы Down должен подгрузить продолжение
	// той же исходной строки, а Up — вернуться по экранным строкам.
	if !positionView(state[1], state[3]-6, state[3]-6, 0, 0) {
		t.Fatal("edge position")
	}
	time.Sleep(20 * time.Millisecond)
	var edge app.DesktopEvent
	for i := 0; i < 3; i++ {
		if !navigationKey(state[1], 0x01000015, 0) {
			t.Fatal("edge Down")
		}
		edge = h.wait("Action")
	}
	if edge.View.Cursor.Offset <= state[3] {
		t.Fatal("Windowed edge stuck", edge, state)
	}
	before := edge.View.Cursor
	if !navigationKey(state[1], 0x01000013, 0) {
		t.Fatal("edge Up")
	}
	edge = h.wait("Action")
	if edge.View.Cursor == before {
		t.Fatal("Up stuck", edge)
	}
	// Возвращаемся к началу перед независимой проверкой Save/Undo.
	if !navigationKey(state[1], 0x01000010, 0x04000000) {
		t.Fatal("CtrlHome")
	}
	h.wait("Action")
	switchTab(1)
	if got := wrapState(t, 0); got[2] != 0 {
		t.Fatal("wrap leaked to second tab", got)
	}
	switchTab(0)
	if got := wrapState(t, 0); got[2] != 2 {
		t.Fatal("tab lost wrap", got)
	}
	if !typeCharacter(state[1], 'X') {
		t.Fatal("type")
	}
	h.wait("Edited")
	h.action(qt.SaveAction, "Action")
	data, err := os.ReadFile(first)
	if err != nil || string(data) != "X"+text {
		t.Fatal("Save inserted LF/lost text", err, len(data))
	}
	h.action(qt.UndoAction, "Action")
	h.action(qt.SaveAction, "Action")
	data, err = os.ReadFile(first)
	if err != nil || string(data) != text {
		t.Fatal("Undo/save", err, len(data))
	}
	if disabled := h.action(qt.WrapAction, "WrapChanged"); disabled.Mode != document.EditFull {
		t.Fatal("disable did not restore Full", disabled)
	}
	if got := wrapState(t, 0); got[2] != 0 || got[3] != uint64(len(text)) {
		t.Fatal("Full restored with different bytes", got)
	}
	h.stop()
}

// TestWordWrapBrowsePageEdge пересекает страницу внутри единственной длинной
// строки без полного чтения файла и сохраняет selection при Shift-навигации.
// t владеет синтетическим SourceRoot и проверяет исходные byte offsets результата.
func TestWordWrapBrowsePageEdge(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "browse-long.txt")
	text := strings.Repeat("ж🙂", 180000)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	h.action(qt.WrapAction, "WrapChanged")
	state := wrapState(t, 650)
	if state[3] > 256<<10 {
		t.Fatal("unbounded Browse", state)
	}
	// Длина resident projection заканчивается на границе скаляра, поэтому
	// используем сам EOF страницы; следующий Down потребует новой страницы.
	if !positionView(state[1], state[3], state[3], 0, 0) {
		t.Fatal("position")
	}
	time.Sleep(30 * time.Millisecond)
	if !navigationKey(state[1], 0x01000015, 0x02000000) {
		t.Fatal("ShiftDown")
	}
	event := wrapNavigation(h)
	if event.View.Cursor.Offset <= state[3] || !event.View.Selection.Active {
		t.Fatal("Browse edge/selection", event, state)
	}
	if event.View.Selection.Range.Start.Offset != state[3] {
		t.Fatal("global anchor lost", event)
	}
	if got := wrapState(t, 0); got[3] > 256<<10 || got[2] != 2 {
		t.Fatal("new page", got)
	}
	before := event.View.Cursor.Offset
	if !navigationKey(state[1], 0x01000013, 0) {
		t.Fatal("Up")
	}
	event = wrapNavigation(h)
	if event.View.Cursor.Offset >= before {
		t.Fatal("Browse Up", event)
	}
	h.stop()
}
