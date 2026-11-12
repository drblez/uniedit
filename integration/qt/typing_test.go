//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// typingDocument получает идентичность показанного Scintilla Document после
// барьера GUI; замена документа при обычной букве означает полную перепроекцию.
func typingDocument(t *testing.T, handle uint64) uint64 {
	t.Helper()
	if !sampleNativeDocument(handle) {
		t.Fatal("document sample")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if p := nativeDocument(); p != 0 {
			return p
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("GUI document barrier")
	return 0
}

// TestDesktopTypingKeepsNativeDocument проверяет полный Qt→Go→State путь
// обычного ввода и IME: окно текста сохраняется, результат Save точен.
func TestDesktopTypingKeepsNativeDocument(t *testing.T) {
	for _, ime := range []bool{false, true} {
		t.Run(map[bool]string{false: "keyboard", true: "IME"}[ime], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "typing.txt")
			if err := os.WriteFile(path, []byte("tail\n"), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
			h.wait("Opened")
			handle := h.handle()
			initial := typingDocument(t, handle)
			var total, maximum time.Duration
			changed := 0
			want := ""
			for i := 0; i < 20; i++ {
				start := time.Now()
				if ime {
					if !commitIME(handle, "я") {
						t.Fatal("IME")
					}
					want += "я"
				} else {
					if !typeCharacter(handle, 'x') {
						t.Fatal("keyboard")
					}
					want += "x"
				}
				h.wait("Edited")
				elapsed := time.Since(start)
				total += elapsed
				if elapsed > maximum {
					maximum = elapsed
				}
				if typingDocument(t, handle) != initial {
					changed++
				}
			}
			t.Logf("key_to_ack_mean=%s max=%s document_replacements=%d", total/20, maximum, changed)
			h.action(qt.SaveAction, "Action")
			got, err := os.ReadFile(path)
			if err != nil || string(got) != want+"tail\n" {
				t.Fatalf("Save: %q, %v", got, err)
			}
			if changed != 0 {
				t.Errorf("ordinary typing replaced native document %d times", changed)
			}
			h.stop()
		})
	}
}

// TestDesktopIMEBurst сохраняет все commit, доставленные пока State ещё
// подтверждает предыдущую букву: IME и клавиатура обязаны иметь общий порядок.
func TestDesktopIMEBurst(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "burst.txt")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	handle := h.handle()
	text := "Непрерывный ввод"
	for _, ch := range text {
		if !commitIME(handle, string(ch)) {
			t.Fatal("IME enqueue")
		}
	}
	waitTypingText(t, handle, text)
	h.action(qt.SaveAction, "Action")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != text {
		t.Fatalf("IME lost commits: saved=%q, err=%v", got, err)
	}
	h.stop()
}

// waitTypingText наблюдает текст до Save, чтобы проверка не замедляла
// пользовательский ввод ожиданием каждого отдельного Edited.
func waitTypingText(t *testing.T, handle uint64, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !typingMatch(handle, want) {
			t.Fatal("text barrier")
		}
		time.Sleep(5 * time.Millisecond)
		if typingField(5) == 1 {
			return
		}
	}
	t.Fatal("не появился полный введённый текст")
}

// startTypingNew ожидает доступность реального New после инициализации сеанса.
func startTypingNew(t *testing.T, base string) *desktopHarness {
	t.Helper()
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !sampleActionReady(qt.NewAction) {
			t.Fatal("New readiness")
		}
		time.Sleep(20 * time.Millisecond)
		if actionIsReady() {
			h.action(qt.NewAction, "Opened")
			return h
		}
	}
	t.Fatal("New не стал доступен")
	return nil
}

// TestDesktopContinuousTypingPaint проверяет видимую реакцию на 100 клавиш
// с периодом 50 мс независимо от ACK, включая русские Qt/IME и Windows QPA.
// Порог 100 мс соответствует принятому в SC-005 профилю отзывчивости GUI.
func TestDesktopContinuousTypingPaint(t *testing.T) {
	cases := []struct {
		name           string
		mode, interval int
	}{{"keyboard", 0, 50}, {"IME", 1, 50}, {"observer_progress", 0, 100}}
	if runtime.GOOS == "windows" && os.Getenv("UNIEDIT_QT_NATIVE") == "1" {
		cases = append(cases, struct {
			name           string
			mode, interval int
		}{"WindowsMessages", 2, 50})
	}
	for _, scenario := range cases {
		t.Run(scenario.name, func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "typing.txt")
			h := startTypingNew(t, base)
			handle := h.handle()
			text := strings.Repeat("ТекстabcЯю", 10)
			if !typingStart(handle, text, scenario.mode, scenario.interval) {
				t.Fatal("typing driver")
			}
			deadline := time.Now().Add(time.Duration(100*scenario.interval)*time.Millisecond + 10*time.Second)
			progress := time.NewTicker(10 * time.Millisecond)
			defer progress.Stop()
			for typingField(1) < uint64(len([]rune(text))) && time.Now().Before(deadline) {
				// Observe синхронный: его очередь нужно читать во время набора.
				// Иначе 100 отдельных правок дают >256 Begin/Data/Edited событий,
				// и быстрый worker блокируется самим измерительным harness.
				select {
				case event := <-h.events:
					if event.Kind == "Failed" {
						t.Fatal("desktop failure", event)
					}
				case <-progress.C:
				}
			}
			t.Logf("sent=%d painted=%d paint_p95=%s paint_max=%s stable_document=%d", typingField(0), typingField(1), time.Duration(typingField(2))*time.Microsecond, time.Duration(typingField(3))*time.Microsecond, typingField(4))
			if typingField(6) != 1 {
				t.Fatal("новый документ не получил фокус клавиатуры без помощи теста")
			}
			if typingField(1) != 100 || typingField(2) > 100000 || typingField(3) > 1000000 || typingField(4) != 1 {
				t.Error("нарушена отзывчивость непрерывного ввода")
			}
			waitTypingText(t, handle, text)
			if !triggerAction(qt.SaveAsAction) {
				t.Fatal("Save As")
			}
			h.answer(1, path)
			h.wait("Action")
			got, err := os.ReadFile(path)
			if err != nil || string(got) != text {
				t.Fatal("Save потерял введённые символы", err)
			}
			if !navigationKey(handle, 0x01000003, 0) {
				t.Fatal("Backspace")
			}
			h.action(qt.SaveAction, "Action")
			got, err = os.ReadFile(path)
			want := string([]rune(text)[:99])
			if err != nil || string(got) != want {
				t.Fatalf("Backspace/Save: %q %v", got, err)
			}
			h.action(qt.UndoAction, "Action")
			h.action(qt.SaveAction, "Action")
			got, err = os.ReadFile(path)
			if err != nil || string(got) != text {
				t.Fatal("Undo потерял текст", err)
			}
			h.stop()
		})
	}
}

// TestDesktopCopyRightBackspace сохраняет порядок копирования, снятия Ctrl+A
// стрелкой и удаления: следующий Ctrl+A/C не должен менять предыдущие клавиши.
func TestDesktopCopyRightBackspace(t *testing.T) {
	base := localDesktopDir(t)
	h := startTypingNew(t, base)
	text := strings.Repeat("ТекстёЯюаб", 10)
	if !commitIME(h.handle(), text) {
		t.Fatal("IME")
	}
	h.wait("Edited")
	h.action(qt.SelectAllAction, "Action")
	if !shortcut(h.handle(), 'C') || !navigationKey(h.handle(), 0x01000014, 0) ||
		!navigationKey(h.handle(), 0x01000003, 0) || !shortcut(h.handle(), 'A') || !shortcut(h.handle(), 'C') {
		t.Fatal("copy/right/backspace/copy")
	}
	// Сохранение стоит за клавишами в той же очереди; файл проверяет root Go.
	path := filepath.Join(base, "backspace.txt")
	if !triggerAction(qt.SaveAsAction) {
		t.Fatal("Save As")
	}
	h.answer(1, path)
	for {
		if e := h.wait("Action"); e.Action == qt.SaveAsAction {
			break
		}
	}
	got, err := os.ReadFile(path)
	want := string([]rune(text)[:99])
	if err != nil || string(got) != want {
		t.Fatalf("Backspace: bytes=%d want=%d err=%v", len(got), len(want), err)
	}
	h.stop()
}

// TestDesktopShutdownDuringSaveAsPrompt завершает ожидание UI, сохраняя dirty
// root через graceful State drain; следующий запуск восстанавливает введённое.
func TestDesktopShutdownDuringSaveAsPrompt(t *testing.T) {
	base := localDesktopDir(t)
	h := startTypingNew(t, base)
	if !commitIME(h.handle(), "н") {
		t.Fatal("IME")
	}
	h.wait("Edited")
	if !triggerAction(qt.SaveAsAction) {
		t.Fatal("Save As")
	}
	shown := false
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		if !typingDialog() {
			t.Fatal("dialog sample")
		}
		time.Sleep(10 * time.Millisecond)
		if typingDialogState() == 1 {
			shown = true
			break
		}
	}
	if !shown {
		t.Fatal("Save As не появился")
	}
	h.stop()
	restored := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")})
	restored.wait("Restored")
	restored.clipboard("н")
	restored.stop()
}

// TestDesktopQueuedActionsPreserveInputOrder проверяет быстрые SelectAll/ввод,
// затем Undo/SelectAll/ввод/Save без ожиданий между пользовательскими действиями.
// t проверяет итог всего файла, а не только отдельные подтверждения обработчиков.
func TestDesktopQueuedActionsPreserveInputOrder(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "queued.txt")
	if err := os.WriteFile(path, []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	handle := h.handle()
	for i, text := range []string{"замена", "второй"} {
		if i > 0 && !triggerAction(qt.UndoAction) {
			t.Fatal("Undo")
		}
		if !triggerAction(qt.SelectAllAction) || !commitIME(handle, text) || !triggerAction(qt.SaveAction) {
			t.Fatal("queued actions")
		}
		for {
			e := h.wait("Action")
			if e.Action == qt.SaveAction {
				break
			}
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != text {
			t.Fatalf("нарушен порядок действий: %q != %q, %v", got, text, err)
		}
	}
	h.stop()
}

// TestDesktopWindowedTypingKeepsPage проверяет UTF-8 wrapped Windowed: карта
// принимает новый root, а уже показанная Document остаётся на месте.
func TestDesktopWindowedTypingKeepsPage(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "wrapped.txt")
	original := strings.Repeat("строка 1234\n", 30000)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	h.action(qt.WrapAction, "WrapChanged")
	handle := h.handle()
	initial := typingDocument(t, handle)
	for i := 0; i < 10; i++ {
		if !commitIME(handle, "я") {
			t.Fatal("IME")
		}
		h.wait("Edited")
		if typingDocument(t, handle) != initial {
			t.Fatal("Windowed typing replaced native document")
		}
	}
	h.action(qt.SaveAction, "Action")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != strings.Repeat("я", 10)+original {
		t.Fatal("Windowed Save потерял текст", err)
	}
	// После ACCEPT новая WindowMap обязана правильно адресовать удаление.
	if !navigationKey(handle, 0x01000003, 0) {
		t.Fatal("Backspace")
	}
	h.action(qt.SaveAction, "Action")
	got, err = os.ReadFile(path)
	if err != nil || string(got) != strings.Repeat("я", 9)+original {
		t.Fatal("Windowed карта не приняла новую ревизию", err)
	}
	h.stop()
}
