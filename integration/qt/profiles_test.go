//go:build integration

package qtprobe

import (
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// answerProfile ожидает native controls и подтверждает реальные поля диалога.
func answerProfile(t *testing.T, name, key string) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if !chooseProfile(name, key) {
			t.Fatal("profile queue")
		}
		time.Sleep(20 * time.Millisecond)
		if profileAnswered() {
			return
		}
	}
	t.Fatal("missing profile dialog")
}

// TestDesktopInitializesWithoutStartupFiles проверяет полный запуск controller
// без входных файлов, включая применение профиля, новый буфер и shutdown workers.
// t владеет изолированным каталогом; проверка не читает пользовательский сеанс.
// При UNIEDIT_QT_NATIVE=1 используются реальные платформа и тема Qt хоста.
func TestDesktopInitializesWithoutStartupFiles(t *testing.T) {
	base := localDesktopDir(t)
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")})
	// Initialized — внутреннее событие; новый буфер доступен после initialize.
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		if !sampleActionReady(qt.NewAction) {
			t.Fatal("startup readiness probe")
		}
		time.Sleep(20 * time.Millisecond)
		if actionIsReady() {
			break
		}
	}
	if !actionIsReady() {
		t.Fatal("меню не стало доступным после запуска")
	}
	h.action(qt.NewAction, "Opened")
	h.stop()
}

// TestProfilesPreserveDirtyFilterAndRestore подтверждает UI-only переключение,
// отказ конфликтов до применения и восстановление после повторного RunDesktop.
func TestProfilesPreserveDirtyFilterAndRestore(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "profile.txt")
	original := "a\nb\nc\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
	h := startDesktop(t, options)
	h.wait("Opened")
	h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, `CHANGE "b" "B" ALL`)
	changed := h.wait("CommandExecuted")
	sendCommand(t, `ONLY "B"`)
	filtered := h.wait("CommandExecuted")
	if !triggerAction(qt.ProfileAction) {
		t.Fatal("profile action")
	}
	answerProfile(t, "ISPF Enhanced", "Ctrl+Shift+F2")
	event := h.wait("ProfileApplied")
	if event.Revision != changed.Revision || event.View.FilterID != filtered.View.FilterID {
		t.Fatal("profile changed document", event)
	}
	if !triggerAction(qt.ProfileAction) {
		t.Fatal("profile action")
	}
	answerProfile(t, "Classic", "Ctrl+S")
	rejected := commandFailure(t, h)
	if rejected.Revision != event.Revision {
		t.Fatal("conflict changed root")
	}
	sendCommand(t, "RESET EXCLUDED")
	h.wait("CommandExecuted")
	h.action(qt.UndoAction, "Action")
	copiedText(t, h, original)
	h.stop()
	h2 := startDesktop(t, options)
	h2.wait("Restored")
	// Enhanced восстановлен: командное поле уже видно, ручного Toggle нет.
	sendCommand(t, "COLS ON")
	h2.wait("CommandExecuted")
	copiedText(t, h2, original)
}

// answerResultFilter вводит полный literal через общий query transfer.
func answerResultFilter(t *testing.T, pattern string) {
	t.Helper()
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); {
		if !searchDialog(pattern, 1, true, false, "") {
			t.Fatal("query queue")
		}
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			return
		}
	}
	t.Fatal("query missing")
}

// TestDerivedResultsDoNotRescanSource проверяет отдельный набор и сохранение
// старого текста после перезаписи файла; соседи изменённой версии недоступны.
func TestDerivedResultsDoNotRescanSource(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "derived.txt")
	original := "head\nERROR disk\nnear\nERROR net\ntail\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if !triggerAction(qt.FindAction) {
		t.Fatal("find")
	}
	answerResultFilter(t, "ERROR")
	h.wait("Action")
	parent := h.wait("SearchFinished")
	if parent.SearchRows != 2 || parent.SearchMatches != 2 {
		t.Fatal(parent)
	}
	if !resultAction(parent.ResultSetID, 0, 0, 5) {
		t.Fatal("neighbours")
	}
	h.wait("ResultContext")
	for i := 0; i < 50; i++ {
		checkContext("3: near")
		time.Sleep(20 * time.Millisecond)
		if contextChecked() {
			break
		}
	}
	if !contextChecked() {
		t.Fatal("same-version neighbours missing")
	}
	// Диск более не содержит совпадений; фильтр обязан читать старый store.
	if err := os.WriteFile(path, []byte("replaced on disk\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Буфер остаётся прежним после явного отказа от перечитывания внешней версии.
	h.wait("ExternalChanged")
	h.answer(0, "")
	h.wait("ExternalChangeResolved")
	if !resultAction(parent.ResultSetID, 0, 0, 4) {
		t.Fatal("filter")
	}
	answerResultFilter(t, "net")
	h.wait("DerivedQueued")
	child := h.wait("SearchFinished")
	if child.ResultSetID == parent.ResultSetID || child.SearchRows != 1 || child.SearchMatches != 1 || child.SearchCompleteness != "Completed" {
		t.Fatal("derived", child)
	}
	if !resultAction(child.ResultSetID, 0, 0, 0) {
		t.Fatal("navigate")
	}
	event := h.wait("ResultNavigated")
	if event.Revision != opened.Revision || !event.View.Selection.Active {
		t.Fatal("derived range", event)
	}
	h.action(qt.CommandAction, "CommandVisibility")
	sendCommand(t, `CHANGE "head" "HEAD" ALL`)
	h.wait("CommandExecuted")
	if !resultAction(parent.ResultSetID, 0, 0, 5) {
		t.Fatal("stale neighbours")
	}
	h.wait("ResultContext")
	for i := 0; i < 50; i++ {
		checkContext("Соседи недоступны")
		time.Sleep(20 * time.Millisecond)
		if contextChecked() {
			break
		}
	}
	if !contextChecked() {
		t.Fatal("new version attributed to old result")
	}
	h.action(qt.UndoAction, "Action")
	copiedText(t, h, original)
}
