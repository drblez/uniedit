//go:build integration

package qtprobe

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// desktopHarness владеет одним реальным controller и worker pool тестового сеанса.
type desktopHarness struct {
	timeout time.Duration // timeout увеличивается только для контрольного файла больше ОЗУ.
	t       *testing.T
	cancel  context.CancelFunc
	events  chan app.DesktopEvent
	done    chan error
	stopped bool
}

// startDesktop создаёт изолированный сеанс и регистрирует обязательный drain.
func startDesktop(t *testing.T, options app.DesktopOptions) *desktopHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &desktopHarness{t: t, cancel: cancel, events: make(chan app.DesktopEvent, 256), done: make(chan error, 1)}
	options.WorkerExecutable = os.Getenv("UNIEDIT_TEST_WORKER")
	options.Observe = func(e app.DesktopEvent) { h.events <- e }
	go func() { h.done <- app.RunDesktop(ctx, application, options) }()
	t.Cleanup(h.stop)
	return h
}

// wait принимает только фактический исход, не маскируя Failed таймерами ожидания.
func (h *desktopHarness) wait(kind string) app.DesktopEvent {
	h.t.Helper()
	limit := h.timeout
	if limit == 0 {
		limit = 30 * time.Second
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		select {
		case e := <-h.events:
			if e.Kind == "Failed" {
				h.t.Fatal("desktop failure", e)
			}
			if e.Kind == kind {
				return e
			}
		case err := <-h.done:
			h.stopped = true
			h.t.Fatal("premature drain", err)
		case <-timer.C:
			h.t.Fatal("нет события", kind)
		}
	}
}

// stop подтверждает завершение владельца и всех workers в пределах срока drain.
func (h *desktopHarness) stop() {
	h.t.Helper()
	if h.stopped {
		return
	}
	h.cancel()
	timer := time.NewTimer(7 * time.Second)
	defer timer.Stop()
	for {
		select {
		case err := <-h.done:
			h.stopped = true
			if err != nil {
				h.t.Error(err)
			}
			return
		case <-h.events:
			// Drain не блокирует финальный checkpoint заполненным Observe.
		case <-timer.C:
			h.t.Error("drain превысил 5 с с допуском harness")
			return
		}
	}
}

// action использует настоящее native меню, а не прямое изменение Go-модели.
func (h *desktopHarness) action(id uint64, kind string) app.DesktopEvent {
	h.t.Helper()
	if !triggerAction(id) {
		h.t.Fatal("action", id)
	}
	return h.wait(kind)
}

// answer ожидает появления native диалога и вводит конкретный выбор пользователя.
func (h *desktopHarness) answer(choice uint64, text string) {
	h.t.Helper()
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		if !answerDialog(choice, text) {
			h.t.Fatal("dialog")
		}
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			return
		}
	}
	h.t.Fatalf("диалог не появился; очередь observer: %d/%d", len(h.events), cap(h.events))
}

// handle получает handle именно показанного редактора.
func (h *desktopHarness) handle() uint64 {
	h.t.Helper()
	if !sampleEditor() {
		h.t.Fatal("sample")
	}
	time.Sleep(20 * time.Millisecond)
	handle := editorHandle()
	if handle == 0 {
		h.t.Fatal("нет редактора")
	}
	return handle
}

// clipboard сверяет полный логический текст через SelectAll и Copy.
func (h *desktopHarness) clipboard(expected string) {
	h.t.Helper()
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	if !checkClipboard(expected) {
		h.t.Fatal("clipboard")
	}
	time.Sleep(20 * time.Millisecond)
	if !clipboardMatches() {
		h.t.Fatal("clipboard отличается")
	}
}

// TestDesktopCloseCancelDiscardSave проверяет все три исхода native закрытия.
func TestDesktopCloseCancelDiscardSave(t *testing.T) {
	for _, choice := range []uint64{0, 2, 1} {
		t.Run(string(rune('0'+choice)), func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "source.txt")
			if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
			h.wait("Opened")
			if !typeCharacter(h.handle(), 'x') {
				t.Fatal("type")
			}
			h.wait("Edited")
			if !triggerAction(qt.CloseTabAction) {
				t.Fatal("close")
			}
			h.answer(choice, "")
			if choice == 0 {
				h.wait("CloseCancelled")
				if !typeCharacter(h.handle(), 'y') {
					t.Fatal("type after cancel")
				}
				h.wait("Edited")
				h.clipboard("xyoriginal\n")
			} else {
				h.wait("Closed")
			}
			raw, err := os.ReadFile(path)
			want := "original\n"
			if choice == 1 {
				want = "xoriginal\n"
			}
			if err != nil || string(raw) != want {
				t.Fatal("неверный исход сохранения", err)
			}
			h.stop()
		})
	}
}

// TestDesktopModalIMEProtectsWithinFiveSeconds проверяет QInputMethodEvent→WAL
// при вложенном native modal event loop, затем единый Undo всего IME commit.
func TestDesktopModalIMEProtectsWithinFiveSeconds(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "source.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	handle := h.handle()
	if !startModal(6000) {
		t.Fatal("modal")
	}
	time.Sleep(30 * time.Millisecond)
	if !modalActive() {
		t.Fatal("modal inactive")
	}
	started := time.Now()
	if !commitIME(handle, "я🙂\n") {
		t.Fatal("IME")
	}
	h.wait("Edited")
	for {
		e := h.wait("Protected")
		if e.Bytes >= 2 {
			break
		}
	}
	elapsed := time.Since(started)
	if elapsed > 5*time.Second || !modalActive() {
		t.Fatal("защита не уложилась в 5 с внутри диалога", elapsed)
	}
	for modalActive() {
		time.Sleep(20 * time.Millisecond)
	}
	h.clipboard("я🙂\noriginal\n")
	h.action(qt.UndoAction, "Action")
	h.clipboard("original\n")
	t.Logf("UNIEDIT_MODAL_WAL_MS=%.3f", float64(elapsed)/float64(time.Millisecond))
	h.stop()
}

// TestDesktopEscAbortsStreamedPasteWithoutPartialRoot проверяет приоритетную
// отмену между порциями и последующий нормальный ввод/общий Undo.
func TestDesktopEscAbortsStreamedPasteWithoutPartialRoot(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "source.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("Opened")
	if !putClipboard(strings.Repeat("large paste\n", 1<<20)) {
		t.Fatal("clipboard")
	}
	time.Sleep(30 * time.Millisecond)
	h.action(qt.PasteAction, "Action")
	h.wait("EditData")
	h.action(qt.CancelAction, "Cancelled")
	if !typeCharacter(h.handle(), 'z') {
		t.Fatal("type")
	}
	h.wait("Edited")
	h.clipboard("zoriginal\n")
	h.action(qt.UndoAction, "Action")
	h.clipboard("original\n")
	h.stop()
}

// localDesktopDir создаёт fixture на локальной FS с поддержанным safe-publish.
func localDesktopDir(t *testing.T) string {
	t.Helper()
	parent := os.Getenv("UNIEDIT_TEST_LOCAL_DIR")
	if !filepath.IsAbs(parent) {
		t.Fatal("UNIEDIT_TEST_LOCAL_DIR должен указывать на локальную FS")
	}
	path, err := os.MkdirTemp(parent, "desktop-phase3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(path); err != nil {
			t.Error(err)
		}
	})
	return path
}

// TestDesktopShutdownDuringDerivedStylingRestoresDirtyRoot проверяет, что
// остановка производного цвета не отменяет State до durable checkpoint текста.
func TestDesktopShutdownDuringDerivedStylingRestoresDirtyRoot(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "active.jsonl")
	text := strings.Repeat("{\"n\":42}\n", 200000)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 32 << 20, Startup: app.StartupOptions{Paths: []string{path}}}
	h := startDesktop(t, options)
	h.wait("Opened")
	if !typeCharacter(h.handle(), 'X') {
		t.Fatal("type")
	}
	h.wait("Edited")
	h.stop()
	options.Startup.Paths = nil
	restored := startDesktop(t, options)
	restored.wait("Restored")
	restored.clipboard("X" + text)
	restored.action(qt.UndoAction, "Action")
	restored.clipboard(text)
	restored.stop()
}

// TestDesktopCloseCancelsPreparingBase проверяет срок закрытия до готовности
// автономной базы: решение не ждёт копирования всего контрольного файла.
func TestDesktopCloseCancelsPreparingBase(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "preparing.txt")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	block := []byte(strings.Repeat("line\n", 1<<17))
	for i := 0; i < 103; i++ {
		if _, err = file.Write(block); err != nil {
			t.Fatal(err)
		}
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	h.wait("BrowseReady")
	started := time.Now()
	h.action(qt.CloseAction, "Exit")
	h.stop()
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatal("close ждал preparation", elapsed)
	}
}

// waitKinds сохраняет независимые асинхронные события независимо от их порядка:
// быстрый отказ необязательной подсветки может прийти раньше Opened.
func (h *desktopHarness) waitKinds(kinds ...string) map[string]app.DesktopEvent {
	h.t.Helper()
	pending := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		pending[kind] = true
	}
	found := make(map[string]app.DesktopEvent, len(kinds))
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for len(pending) > 0 {
		select {
		case event := <-h.events:
			if event.Kind == "Failed" {
				h.t.Fatal("desktop failure", event)
			}
			if pending[event.Kind] {
				found[event.Kind] = event
				delete(pending, event.Kind)
			}
		case err := <-h.done:
			h.stopped = true
			h.t.Fatal("premature drain", err)
		case <-timer.C:
			h.t.Fatal("нет событий", pending)
		}
	}
	return found
}
