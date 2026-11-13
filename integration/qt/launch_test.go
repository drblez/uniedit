//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/launch"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktopExternalLaunch сохраняет dirty вкладку, принимает Unicode-путь
// с флагами, повторно активирует identity и продолжает после ошибки файла.
func TestDesktopExternalLaunch(t *testing.T) {
	base := localDesktopDir(t)
	one, two := filepath.Join(base, "первый файл.log"), filepath.Join(base, "второй файл.log")
	for _, p := range []string{one, two} {
		if err := os.WriteFile(p, []byte(filepath.Base(p)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	requests := make(chan launch.Request)
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{one}}, LaunchRequests: requests})
	first := h.wait("Opened")
	if !commitIME(h.handle(), "x") {
		t.Fatal("IME")
	}
	h.wait("Edited")
	send := func(r launch.Request) {
		t.Helper()
		select {
		case requests <- r:
		case <-time.After(5 * time.Second):
			t.Fatal("handoff blocked")
		}
		h.wait("ActivatedWindow")
	}
	send(launch.Request{Paths: []string{two}, ReadOnly: true})
	second := h.wait("Opened")
	if !second.ReadOnly || second.DocumentID == first.DocumentID {
		t.Fatal(second)
	}
	h.clipboard(filepath.Base(two))
	if !commitIME(h.handle(), "blocked") {
		t.Fatal("IME")
	}
	h.clipboard(filepath.Base(two))
	send(launch.Request{Paths: []string{one}})
	if again := h.wait("Activated"); again.DocumentID != first.DocumentID {
		t.Fatal(again)
	}
	h.clipboard("x" + filepath.Base(one))
	// Ошибка отдельного файла не закрывает приём следующих внешних запросов.
	send(launch.Request{Paths: []string{filepath.Join(base, "missing.log")}})
	waitFailure := func() {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-h.events:
				if e.Kind == "Failed" {
					return
				}
			case <-timer.C:
				t.Fatal("нет исхода отсутствующего файла")
			case err := <-h.done:
				h.stopped = true
				t.Fatal("desktop stopped", err)
			}
		}
	}
	waitFailure()
	send(launch.Request{Paths: []string{two}, Browse: true})
	if again := h.wait("Activated"); again.DocumentID != second.DocumentID {
		t.Fatal(again)
	}
	h.clipboard(filepath.Base(two))
	close(requests)
	h.stop()
}

// TestDesktopFilesystemReadOnly открывает обычный startup путь без --read-only,
// проверяет запрет IME и Save, копирование и сохранность исходного файла.
func TestDesktopFilesystemReadOnly(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "только чтение.log")
	text := "права чтения\r\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0600) })
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
	e := h.wait("Opened")
	if !e.ReadOnly || e.Mode != document.EditFull {
		t.Fatal(e)
	}
	if !sampleActionReady(qt.SaveAction) {
		t.Fatal("Save probe")
	}
	time.Sleep(20 * time.Millisecond)
	if actionIsReady() {
		t.Fatal("Save разрешён")
	}
	if !commitIME(h.handle(), "blocked") {
		t.Fatal("IME")
	}
	h.clipboard(text)
	h.stop()
	if b, err := os.ReadFile(path); err != nil || string(b) != text {
		t.Fatal("source changed", err)
	}
}
