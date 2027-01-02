//go:build integration

package qtprobe

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// sessionDesktop сохраняет диагностику также для первых открытий, до восстановления.
func sessionDesktop(t *testing.T, options app.DesktopOptions) *desktopHarness {
	t.Helper()
	options.LogPath = filepath.Join(options.BasePath, "session-test-logs")
	h := startDesktop(t, options)
	t.Cleanup(func() {
		if t.Failed() {
			h.stop()
			data, _ := os.ReadFile(filepath.Join(options.LogPath, "uniedit.log"))
			t.Logf("session log: %s", data)
		}
	})
	return h
}

// sessionStart ждёт реальный исход initialize; пустой сеанс сообщает его
// только в журнал. Смещение исключает строки предыдущего запуска того же профиля.
func sessionStart(t *testing.T, options app.DesktopOptions) (*desktopHarness, app.DesktopEvent) {
	t.Helper()
	options.LogPath = filepath.Join(options.BasePath, "session-test-logs")
	logPath := filepath.Join(options.LogPath, "uniedit.log")
	old, _ := os.ReadFile(logPath)
	h := sessionDesktop(t, options)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case e := <-h.events:
			if e.Kind == "Failed" {
				t.Fatal(e)
			}
			if e.Kind == "Restored" {
				return h, e
			}
		case <-tick.C:
			data, _ := os.ReadFile(logPath)
			if len(data) >= len(old) && strings.Contains(string(data[len(old):]), "outcome=Initialized") {
				return h, app.DesktopEvent{Kind: "Initialized"}
			}
		case err := <-h.done:
			h.stopped = true
			t.Fatal("startup stopped", err)
		case <-timer.C:
			data, _ := os.ReadFile(logPath)
			t.Fatalf("startup: %s", data)
		}
	}
}

// sessionPanels снимает видимость панелей после подтверждённого GUI барьера.
func sessionPanels(t *testing.T) int {
	t.Helper()
	if !sessionUIRead() {
		t.Fatal("panel read")
	}
	for until := time.Now().Add(time.Second); time.Now().Before(until); {
		if v := sessionUIState(); v >= 0 {
			return v
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("panel state")
	return -1
}

// TestDesktopClosedTabStaysClosed проверяет настоящий крестик после восстановления
// и ещё два запуска; закрытый документ не должен воскресать из старого checkpoint.
func TestDesktopClosedTabStaysClosed(t *testing.T) {
	for _, scenario := range []string{"clean", "discard", "discard_on_exit", "filter"} {
		dirty := scenario == "discard"
		t.Run(scenario, func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "closed.txt")
			if err := os.WriteFile(path, []byte("source\n"), 0600); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
			h := sessionDesktop(t, options)
			h.wait("Opened")
			if scenario == "discard_on_exit" {
				if !commitIME(h.handle(), "я") {
					t.Fatal("edit before exit")
				}
				h.wait("Edited")
				if !triggerAction(qt.CloseAction) {
					t.Fatal("exit")
				}
				h.answer(2, "")
				h.wait("Exit")
			}
			h.stop()
			options.Startup.Paths = nil
			var e app.DesktopEvent
			h, e = sessionStart(t, options)
			if e.Kind != "Restored" || e.Bytes != 1 {
				t.Fatal("restore source", e)
			}
			if dirty {
				if !commitIME(h.handle(), "я") {
					t.Fatal("edit")
				}
				h.wait("Edited")
			}
			if scenario == "filter" {
				filterQuery(t, h, qt.OnlyAction, "source")
			}
			if !closeTab(0) {
				t.Fatal("tab cross")
			}
			if dirty {
				h.answer(2, "")
			}
			h.wait("Closed")
			h.stop()
			for range 2 {
				h, e = sessionStart(t, options)
				if e.Kind != "Initialized" {
					t.Fatalf("закрытая вкладка восстановилась: %+v", e)
				}
				if !sampleTabs() {
					t.Fatal("tabs")
				}
				time.Sleep(20 * time.Millisecond)
				if tabCount() != 0 {
					t.Fatal("closed tabs", tabCount())
				}
				h.stop()
			}
		})
	}
}

// TestDesktopClosingLastFileOpensEditableBlank проверяет вкладку после закрытия и восстановление её правок.
func TestDesktopClosingLastFileOpensEditableBlank(t *testing.T) {
	base := localDesktopDir(t)
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
	for _, name := range []string{"first.txt", "second.txt"} {
		path := filepath.Join(base, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		options.Startup.Paths = append(options.Startup.Paths, path)
	}
	h := sessionDesktop(t, options)
	first, second := h.wait("Opened"), h.wait("Opened")
	for _, opened := range []app.DesktopEvent{first, second} {
		if !closeTab(0) {
			t.Fatal("крестик вкладки недоступен")
		}
		if closed := h.wait("Closed"); closed.DocumentID != opened.DocumentID {
			t.Fatal(closed)
		}
		if opened.DocumentID == first.DocumentID {
			h.clipboard("second.txt")
		}
	}
	if !commitIME(h.handle(), "Новый текст") {
		t.Fatal("пустая вкладка недоступна для ввода")
	}
	if edited := h.wait("Edited"); edited.DocumentID == first.DocumentID || edited.DocumentID == second.DocumentID {
		t.Fatal(edited)
	}
	h.clipboard("Новый текст")
	h.stop()
	options.Startup.Paths = nil
	h, restored := sessionStart(t, options)
	if restored.Kind != "Restored" || restored.Bytes != 1 {
		t.Fatal(restored)
	}
	h.clipboard("Новый текст")
}

// TestDesktopPanelVisibilityPersists проверяет F2 и панель строковых команд:
// runtime переключатели должны переживать выход, а не сбрасываться к имени профиля.
func TestDesktopPanelVisibilityPersists(t *testing.T) {
	base := localDesktopDir(t)
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
	h, _ := sessionStart(t, options)
	if !triggerAction(qt.ProfileAction) {
		t.Fatal("profile")
	}
	answerProfile(t, "ISPF Enhanced", "")
	h.wait("ProfileApplied")
	if sessionPanels(t)&3 != 3 {
		t.Fatal("ISPF panels")
	}
	if !sessionUIF2() {
		t.Fatal("F2")
	}
	h.wait("CommandVisibility")
	h.action(qt.LineCommandsAction, "LineCommandsVisibility")
	if sessionPanels(t)&3 != 0 {
		t.Fatal("panels did not hide")
	}
	h.stop()
	h, _ = sessionStart(t, options)
	if sessionPanels(t)&3 != 0 {
		t.Error("скрытые панели появились после запуска")
	}
	h.stop()
}

// TestDesktopWrapPersistsPerTab проверяет независимый wrap двух восстановленных
// файлов; чтение и повторный выход не должны сбрасывать сохранённый переключатель.
func TestDesktopWrapPersistsPerTab(t *testing.T) {
	base := localDesktopDir(t)
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
	for _, name := range []string{"wrapped.txt", "plain.txt"} {
		path := filepath.Join(base, name)
		if err := os.WriteFile(path, []byte(strings.Repeat("текст ", 100)+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		options.Startup.Paths = append(options.Startup.Paths, path)
	}
	h := sessionDesktop(t, options)
	h.wait("Opened")
	h.wait("Opened")
	liveSelectTab(t, 0)
	h.action(qt.WrapAction, "WrapChanged")
	h.stop()
	options.Startup.Paths = nil
	for range 2 {
		var e app.DesktopEvent
		h, e = sessionStart(t, options)
		if e.Kind != "Restored" || e.Bytes != 2 {
			t.Fatal("restore", e)
		}
		// Проверяем по заголовкам: порядок восстановления также может оказаться дефектным.
		for _, check := range []struct {
			title string
			wrap  bool
		}{{"wrapped.txt", true}, {"plain.txt", false}} {
			if !sessionUISelectTitle(check.title) {
				t.Fatal("select title")
			}
			deadline := time.Now().Add(time.Second)
			for sessionUISelected() != 1 {
				if time.Now().After(deadline) {
					t.Fatal("missing title", check.title)
				}
				time.Sleep(time.Millisecond)
			}
			if got := sessionPanels(t)&8 != 0; got != check.wrap {
				t.Errorf("%s wrap=%v want=%v", check.title, got, check.wrap)
			}
		}
		h.stop()
	}
}

// sessionDetails ждёт снимок GUI без обращения к QObject из Go-потока.
func sessionDetails(t *testing.T) [14]int64 {
	t.Helper()
	if !sessionDetailsRead() {
		t.Fatal("details queue")
	}
	for until := time.Now().Add(time.Second); sessionDetail(0) == 0; {
		if time.Now().After(until) {
			t.Fatal("details pending")
		}
		time.Sleep(time.Millisecond)
	}
	var values [14]int64
	for i := range values {
		values[i] = sessionDetail(i)
	}
	return values
}

// TestDesktopLayoutAndPositionPersist проверяет настоящие перетаскивание вкладок,
// dock/toolbar, zoom, cursor/selection и обе прокрутки после двух запусков.
func TestDesktopLayoutAndPositionPersist(t *testing.T) {
	base := localDesktopDir(t)
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
	for _, name := range []string{"first.txt", "second.txt"} {
		path := filepath.Join(base, name)
		if err := os.WriteFile(path, []byte(strings.Repeat(strings.Repeat("x", 200)+"\n", 100)), 0600); err != nil {
			t.Fatal(err)
		}
		options.Startup.Paths = append(options.Startup.Paths, path)
	}
	h := sessionDesktop(t, options)
	h.wait("Opened")
	h.wait("Opened")
	if !sessionLayoutChange() {
		t.Fatal("change layout")
	}
	sessionDetails(t)
	h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, "COLS ON")
	h.wait("CommandExecuted")
	if !positionView(h.handle(), 1210, 1230, 603, 24) {
		t.Fatal("position")
	}
	time.Sleep(30 * time.Millisecond)
	before := sessionDetails(t)
	if before[5] != 3 || before[6] != 1210 || before[7] != 1230 || before[9] != 24 {
		t.Fatal("fixture", before)
	}
	h.stop()
	options.Startup.Paths = nil
	for range 2 {
		var e app.DesktopEvent
		h, e = sessionStart(t, options)
		if e.Kind != "Restored" || e.Bytes != 2 {
			t.Fatal(e)
		}
		after := sessionDetails(t)
		// Qt корректирует геометрию, если сохранённое окно больше доступного экрана.
		// Размер 760×560 с рамкой помещается и в рабочую область Windows CI.
		indices := []int{2, 3, 4, 5, 6, 7, 8, 9, 11, 12}
		if os.Getenv("UNIEDIT_QT_NATIVE") == "1" {
			indices = append(indices, 1)
		}
		for _, i := range indices {
			if before[i] != after[i] {
				t.Errorf("state[%d] before=%d after=%d; all=%v", i, before[i], after[i], after)
			}
		}
		h.stop()
	}
}

// searchOptionRoundTrip закрывает настоящую поисковую панель отменой и ждёт
// durable PanelState. Возвращает hash всех параметров, кроме текста операции.
func searchOptionRoundTrip(t *testing.T, h *desktopHarness, change bool) uint64 {
	t.Helper()
	if !triggerAction(qt.FindAction) {
		t.Fatal("find")
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		if !sessionSearchOptions(change) {
			t.Fatal("search options")
		}
		time.Sleep(10 * time.Millisecond)
		if hash := sessionSearchHash(); hash != 0 {
			if change {
				h.wait("PanelState")
			} else {
				h.wait("Action")
			}
			return hash
		}
		if time.Now().After(deadline) {
			t.Fatal("search dialog missing")
		}
	}
}

// TestDesktopSearchSettingsPersist проводит все опции поиска через native→Go→
// private profile journal→новый controller; закрытие отменой также сохраняет настройки.
func TestDesktopSearchSettingsPersist(t *testing.T) {
	base := localDesktopDir(t)
	h := startTypingNew(t, base)
	expected := searchOptionRoundTrip(t, h, true)
	h.stop()
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
	h, _ = sessionStart(t, options)
	if got := searchOptionRoundTrip(t, h, false); got != expected {
		t.Errorf("settings hash=%x want=%x", got, expected)
	}
	h.stop()
}

// TestDesktopBrowseSettingsPersist восстанавливает лог без автономной Edit-копии,
// независимые wrap/Follow/autoscroll и повторно проверяет настоящий крестик вкладки.
func TestDesktopBrowseSettingsPersist(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "live.log")
	text := strings.Repeat("строка для слежения\n", 100)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}}
	h := sessionDesktop(t, options)
	h.wait("BrowseOpened")
	h.action(qt.WrapAction, "WrapChanged")
	h.action(qt.FollowAction, "Action")
	h.action(qt.AutoScrollAction, "Action")
	before := sessionDetails(t)
	if before[10] != 3 || sessionPanels(t)&8 == 0 {
		t.Fatal("browse fixture", before)
	}
	h.stop()
	options.Startup.Paths = nil
	options.Startup.Browse = false
	for range 2 {
		var e app.DesktopEvent
		h, e = sessionStart(t, options)
		if e.Kind != "Restored" || e.Bytes != 1 {
			t.Fatal("restore browse", e)
		}
		if got := sessionDetails(t); got[10] != 3 || sessionPanels(t)&8 == 0 {
			t.Fatal("browse settings", got)
		}
		appendLiveText(t, path, "после запуска\n")
		h.wait("FollowAppend")
		h.stop()
	}
	h, _ = sessionStart(t, options)
	if !closeTab(0) {
		t.Fatal("browse cross")
	}
	h.wait("Closed")
	h.stop()
	h, e := sessionStart(t, options)
	if e.Kind != "Initialized" {
		t.Fatal("closed browse reopened", e)
	}
	h.stop()
}

// TestDesktopReadOnlyFormatPersists проверяет BOM/UTF-16/EOL и явный ReadOnly
// после запуска без --read-only; native IME не должен менять защищённый документ.
func TestDesktopReadOnlyFormatPersists(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "readonly.txt")
	text := "а\r\nб\r\n"
	units := utf16.Encode([]rune(text))
	data := make([]byte, 2+len(units)*2)
	data[0], data[1] = 255, 254
	for i, v := range units {
		binary.LittleEndian.PutUint16(data[2+i*2:], v)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{ReadOnly: true, Paths: []string{path}}}
	h := sessionDesktop(t, options)
	h.wait("Opened")
	before := sessionDetails(t)
	h.stop()
	options.Startup = app.StartupOptions{}
	h, e := sessionStart(t, options)
	if e.Kind != "Restored" || e.Bytes != 1 {
		t.Fatal(e)
	}
	after := sessionDetails(t)
	if before[13] != after[13] {
		t.Fatal("format changed", before, after)
	}
	if !sampleActionReady(qt.SaveAction) {
		t.Fatal("save probe")
	}
	time.Sleep(20 * time.Millisecond)
	if actionIsReady() {
		t.Fatal("ReadOnly lost")
	}
	if !commitIME(h.handle(), "x") {
		t.Fatal("IME")
	}
	if !typeCharacter(h.handle(), 'y') {
		t.Fatal("readonly key")
	}
	h.clipboard(text)
	h.stop()
	stored, err := os.ReadFile(path)
	if err != nil || string(stored) != string(data) {
		t.Fatal("read-only source changed", err)
	}
}
