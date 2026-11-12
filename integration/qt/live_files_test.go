//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// appendLiveText дописывает только синтетический файл и подтверждает Close.
func appendLiveText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(text)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
}

// TestLiveOwnLogNavigation воспроизводит чтение журнала, который сама навигация
// продолжает дописывать. t владеет изолированными логами и пользовательским буфером.
func TestLiveOwnLogNavigation(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "welcome.txt")
	if err := os.WriteFile(path, []byte("welcome"), 0600); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(base, "logs")
	if err := os.Mkdir(logs, 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logs, "uniedit.log")
	if err := os.WriteFile(logPath, []byte(strings.Repeat("исходная запись журнала\n", 500)), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), LogPath: logs, Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	h.action(qt.ShowLogAction, "BrowseOpened")
	for _, wrap := range []bool{false, true} {
		if wrap {
			h.action(qt.WrapAction, "WrapChanged")
		}
		for i := 0; i < 4; i++ {
			appendLiveText(t, logPath, "дописанная запись\n")
			if !navigationKey(h.handle(), 0x01000017, 0) {
				t.Fatal("PageDown")
			}
			h.wait("Browsed")
		}
		h.action(qt.SelectAllAction, "Action")
		h.action(qt.CopyAction, "Action")
	}
	h.wait("FollowAppend")
	// Поиск идёт по принятому префиксу живого журнала; диагностика самого
	// запроса продолжает дописывать исходник, не отменяя результат.
	if !triggerAction(qt.FindAction) {
		t.Fatal("Find")
	}
	answerResultFilter(t, "исходная запись журнала")
	result := h.wait("SearchFinished")
	if result.SearchRows != 500 || result.SearchCompleteness != "Completed" {
		t.Fatal("live search", result)
	}
	if !resultAction(result.ResultSetID, 0, 0, 0) {
		t.Fatal("result navigation")
	}
	h.wait("ResultNavigated")
	h.stop()
}

// TestLiveFollowStartsAfterAppend подтверждает включение слежения уже после
// изменения размера. t проверяет живой источник, а не копию журнала.
func TestLiveFollowStartsAfterAppend(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "live.log")
	if err := os.WriteFile(path, []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	appendLiveText(t, path, "before Follow\n")
	h.action(qt.FollowAction, "Action")
	appendLiveText(t, path, "after Follow\n")
	h.wait("FollowAppend")
	copiedText(t, h, "first\nbefore Follow\nafter Follow\n")
	h.stop()
}

// TestLiveEditorNotifiesBeforeSave требует предупреждения без нажатия Save;
// t сохраняет dirty буфер при Cancel и проверяет запрет тихой перезаписи.
func TestLiveEditorNotifiesBeforeSave(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "edit.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	if !typeCharacter(h.handle(), 'X') {
		t.Fatal("type")
	}
	h.wait("Edited")
	if err := os.WriteFile(path, []byte("external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h.timeout = 3 * time.Second
	h.wait("ExternalChanged")
	h.answer(0, "")
	h.wait("ExternalChangeResolved")
	appendLiveText(t, path, "still writing\n")
	time.Sleep(600 * time.Millisecond)
	copiedText(t, h, "Xoriginal\n")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "external\nstill writing\n" {
		t.Fatal("external file lost", err)
	}
	h.stop()
}

// TestLiveEditorSaveAsProtectsSource проверяет, что даже повторный выбор старого
// имени не перезапишет внешний файл; t проверяет отдельную копию и Undo после Save As.
func TestLiveEditorSaveAsProtectsSource(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "edit.txt")
	copyPath := filepath.Join(base, "copy.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	if !typeCharacter(h.handle(), 'X') {
		t.Fatal("type")
	}
	h.wait("Edited")
	if err := os.WriteFile(path, []byte("external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h.wait("ExternalChanged")
	h.answer(1, "")
	h.answer(1, path)
	// Нельзя перезаписать исходник: снова предлагаем сохранить как.
	h.answer(1, "")
	h.answer(1, copyPath)
	h.wait("SavedAs")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "external\n" {
		t.Fatal("source overwritten", err)
	}
	data, err = os.ReadFile(copyPath)
	if err != nil || string(data) != "Xoriginal\n" {
		t.Fatal("copy lost", err, string(data))
	}
	h.action(qt.UndoAction, "Action")
	h.action(qt.SaveAction, "Action")
	data, err = os.ReadFile(copyPath)
	if err != nil || string(data) != "original\n" {
		t.Fatal("Undo lost", err)
	}
	h.stop()
}

// liveSelectTab переключает настоящую вкладку и ждёт GUI token.
func liveSelectTab(t *testing.T, index int) {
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
	t.Fatal("tab not selected")
}

// TestLiveEditorReloadPreservesTab проверяет подтверждение dirty, новую версию
// и сохранение места вкладки/переноса. t владеет обоими файлами.
func TestLiveEditorReloadPreservesTab(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "edit.txt")
	other := filepath.Join(base, "other.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("other tab"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path, other}}})
	h.wait("Opened")
	h.wait("Opened")
	liveSelectTab(t, 0)
	h.action(qt.WrapAction, "WrapChanged")
	if !typeCharacter(h.handle(), 'X') {
		t.Fatal("type")
	}
	h.wait("Edited")
	if err := os.WriteFile(path, []byte("external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h.wait("ExternalChanged")
	h.answer(2, "")
	h.answer(0, "")
	h.wait("ExternalChangeResolved")
	copiedText(t, h, "Xoriginal\n")
	// Явный Save снова предлагает безопасный выбор для исходного файла.
	if !triggerAction(qt.SaveAction) {
		t.Fatal("Save")
	}
	h.answer(2, "")
	h.answer(1, "")
	h.wait("Reloaded")
	if state := wrapState(t, 0); state[2] != 2 {
		t.Fatal("reload lost wrap", state)
	}
	liveSelectTab(t, 0)
	copiedText(t, h, "external\n")
	liveSelectTab(t, 1)
	copiedText(t, h, "other tab")
	sampleTabs()
	time.Sleep(20 * time.Millisecond)
	if tabCount() != 2 {
		t.Fatal("reload created duplicate tab", tabCount())
	}
	h.stop()
}

// TestLiveFollowCatchesUpBurst принимает EOF большого append без полного decode,
// но не показывает половину UTF-8 scalar. t проверяет обе границы и последующий carry.
func TestLiveFollowCatchesUpBurst(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "burst.log")
	if err := os.WriteFile(path, []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	h.action(qt.FollowAction, "Action")
	burst := strings.Repeat("x", 1<<20)
	started := time.Now()
	appendLiveText(t, path, burst+"\xf0\x9f")
	h.wait("FollowAppend")
	t.Logf("LIVE_BURST bytes=%d notification_ms=%.3f", len(burst), float64(time.Since(started))/float64(time.Millisecond))
	event := h.action(qt.SelectAllAction, "Action")
	if !event.View.Selection.Active || event.View.Selection.Range.End.Offset != uint64(len("first\n")+len(burst)) {
		t.Fatal("burst EOF/carry", event)
	}
	appendLiveText(t, path, "\x99\x82\n")
	h.wait("FollowAppend")
	event = h.action(qt.SelectAllAction, "Action")
	if event.View.Selection.Range.End.Offset != uint64(len("first\n")+len(burst)+5) {
		t.Fatal("completed scalar lost", event)
	}
	h.stop()
}

// TestLiveBrowseAfterAppend сохраняет ручной выбор Follow: t читает принятый
// префикс и копирует его после append, без отказов и автоматической смены режима.
func TestLiveBrowseAfterAppend(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "browse.log")
	original := strings.Repeat("old line\n", 500)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	appendLiveText(t, path, "new line\n")
	if !navigationKey(h.handle(), 0x01000017, 0) {
		t.Fatal("PageDown")
	}
	wrapNavigation(h)
	copiedText(t, h, original)
	h.action(qt.FollowAction, "Action")
	h.wait("FollowAppend")
	copiedText(t, h, original+"new line\n")
	h.stop()
}

// TestLiveContinuousFollowNavigation воспроизводит дописывание во время стрелок
// и PageDown; t проверяет оба layout, rotation/truncate и физическое закрытие writer.
func TestLiveContinuousFollowNavigation(t *testing.T) {
	for _, wrap := range []bool{false, true} {
		t.Run(map[bool]string{false: "Plain", true: "Wrapped"}[wrap], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "continuous.log")
			if err := os.WriteFile(path, []byte(strings.Repeat("line русская🙂\n", 500)), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
			h.wait("BrowseOpened")
			h.action(qt.FollowAction, "Action")
			if wrap {
				h.action(qt.WrapAction, "WrapChanged")
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			stop := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				ticker := time.NewTicker(2 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stop:
						done <- f.Close()
						return
					case <-ticker.C:
						if _, err := f.WriteString("дописано🙂\n"); err != nil {
							done <- err
							_ = f.Close()
							return
						}
					}
				}
			}()
			stopped := false
			stopWriter := func() {
				if !stopped {
					stopped = true
					close(stop)
					if err := <-done; err != nil {
						t.Error(err)
					}
				}
			}
			t.Cleanup(stopWriter)
			for i := 0; i < 16; i++ {
				key := uint32(0x01000017)
				if i%3 == 0 {
					key = 0x01000013
				}
				if !navigationKey(h.handle(), key, 0) {
					t.Fatal("navigation")
				}
				wrapNavigation(h)
			}
			stopWriter()
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("replacement\n"), 0600); err != nil {
				t.Fatal(err)
			}
			h.wait("FollowReplaced")
			copiedText(t, h, "replacement\n")
			if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
			h.wait("FollowTruncated")
			appendLiveText(t, path, "recovered\n")
			h.wait("FollowAppend")
			copiedText(t, h, "recovered\n")
			h.stop()
		})
	}
}

// TestLiveManualNavigationPausesAutoScroll подтверждает немедленный переход
// к EOF и ручное исследование без возврата вниз. t сравнивает реальные viewport offsets.
func TestLiveManualNavigationPausesAutoScroll(t *testing.T) {
	for _, wrap := range []bool{false, true} {
		t.Run(map[bool]string{false: "Plain", true: "Wrapped"}[wrap], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "scroll.log")
			if err := os.WriteFile(path, []byte(strings.Repeat("line text\n", 3000)), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
			h.wait("BrowseOpened")
			h.action(qt.FollowAction, "Action")
			if wrap {
				h.action(qt.WrapAction, "WrapChanged")
			}
			end := h.action(qt.AutoScrollAction, "Action")
			if end.View.Cursor.Offset != 30000 {
				t.Fatal("auto-scroll did not go to EOF", end)
			}
			wrapState(t, 0)
			if wrapField(7) != 1 {
				t.Fatal("auto-scroll not enabled")
			}
			if !navigationKey(h.handle(), 0x01000016, 0) {
				t.Fatal("PageUp")
			}
			wrapNavigation(h)
			wrapState(t, 0)
			if wrapField(7) != 0 {
				t.Fatal("manual navigation did not pause auto-scroll")
			}
			before := h.action(qt.CopyAction, "Action")
			appendLiveText(t, path, strings.Repeat("appended\n", 100))
			h.wait("FollowAppend")
			after := h.action(qt.CopyAction, "Action")
			if after.View.Viewport.Offset != before.View.Viewport.Offset {
				t.Fatal("viewport jumped during manual inspection", before.View, after.View)
			}
			h.stop()
		})
	}
}
