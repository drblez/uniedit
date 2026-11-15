//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

func answerDevelopment(t *testing.T, h *desktopHarness, settings string) {
	t.Helper()
	if !triggerAction(qt.ProfileAction) {
		t.Fatal("не удалось открыть настройки")
	}
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); {
		if !developmentSettings(settings) {
			t.Fatal("не удалось заполнить настройки")
		}
		time.Sleep(20 * time.Millisecond)
		if developmentAnswered() {
			h.wait("ProfileApplied")
			return
		}
	}
	t.Fatal("панель настроек не появилась")
}

func developmentState(t *testing.T, token uint64) [10]uint64 {
	t.Helper()
	if !sampleDevelopment(token) {
		t.Fatal("не удалось запросить параметры текста")
	}
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); {
		if developmentField(0) == token {
			var state [10]uint64
			for index := range state {
				state[index] = developmentField(index)
			}
			return state
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("нет параметров текста")
	return [10]uint64{}
}

func TestDevelopmentSettingsPersistAndFit(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "code.go")
	if err := os.WriteFile(path, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
	h := startDesktop(t, options)
	h.wait("Opened")
	answerDevelopment(t, h, `{"size":17,"fit":false,"rows":30,"columns":100,"tab_width":8,"spaces":true,"auto_indent":true,"whitespace":true,"endings":true,"guides":true,"edge":100,"ui_size":14}`)
	state := developmentState(t, 1)
	if state[1] != 1700 || state[2] != 8 || state[3] != 0 || state[4] != 1 || state[5] != 1 {
		t.Fatal("настройки не применены", state)
	}
	if state[8] != 1400 || state[9] != 1400 {
		t.Fatal("размер интерфейса не применён", state)
	}
	h.stop()
	h = startDesktop(t, options)
	h.wait("Restored")
	state = developmentState(t, 2)
	if state[1] != 1700 || state[2] != 8 || state[3] != 0 || state[4] != 1 || state[5] != 1 {
		t.Fatal("настройки не восстановлены", state)
	}
	if state[8] != 1400 || state[9] != 1400 {
		t.Fatal("размер интерфейса не восстановлен", state)
	}
	h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, "COLS ON")
	h.wait("CommandExecuted")
	if state = developmentState(t, 3); state[6] != 1 {
		t.Fatal("шкала находится вне области вкладки", state)
	}
	if !sampleWrap(4, 1200) {
		t.Fatal("не удалось увеличить ширину окна")
	}
	answerDevelopment(t, h, `{"fit":true,"rows":30,"columns":100,"ui_match_text":true}`)
	wide := developmentState(t, 4)
	if !sampleWrap(5, 760) {
		t.Fatal("не удалось изменить размер окна")
	}
	time.Sleep(100 * time.Millisecond)
	narrow := developmentState(t, 6)
	if narrow[1] >= wide[1] || narrow[6] != 1 {
		t.Fatal("размер шрифта не подстроился под окно", wide, narrow)
	}
	if narrow[8] != narrow[1] || narrow[9] != narrow[1] {
		t.Fatal("интерфейс не следует размеру текста", narrow)
	}
}

func TestDevelopmentCommandsOneUndo(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "code.txt")
	original := "ёж\nabc\nxyz\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	state := developmentState(t, 20)
	for _, trial := range []struct {
		message       uint32
		anchor, caret uint64
		want          string
	}{
		{2469, 0, 0, "ёж\nёж\nabc\nxyz\n"},
		{2620, 5, 5, "abc\nёж\nxyz\n"},
		{2621, 5, 5, "ёж\nxyz\nabc\n"},
		{2327, 0, 9, "\tёж\n\tabc\nxyz\n"},
		{2341, 0, 4, "ЁЖ\nabc\nxyz\n"},
	} {
		if !positionView(state[7], trial.anchor, trial.caret, 0, 0) || !developmentCommand(trial.message) {
			t.Fatal("не удалось выполнить команду", trial.message)
		}
		h.wait("Edited")
		copiedText(t, h, trial.want)
		h.action(qt.UndoAction, "Action")
		copiedText(t, h, original)
	}
}
