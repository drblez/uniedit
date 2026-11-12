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

// TestSearchCancelRetainsStateOwnerAndCheckpoints повторяет Cancel с двумя
// защищёнными документами; проверяет не только Cancelled, но и здоровье workers
// и обязательный финальный checkpoint всех документов при штатном shutdown.
func TestSearchCancelRetainsStateOwnerAndCheckpoints(t *testing.T) {
	base := localDesktopDir(t)
	corpus := filepath.Join(base, "corpus")
	if err := os.Mkdir(corpus, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(corpus, "source.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	// Fixture также строится bounded порциями: полная 64-МиБ []byte+string копия
	// под race искажала baseline RSS перед проверкой самого приложения.
	chunk := []byte(strings.Repeat("ERROR"+strings.Repeat("x", 1018)+"\n", 1024))
	for range 64 {
		if _, err = file.Write(chunk); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), LogPath: filepath.Join(base, "logs")}
	// Сохраняем причину фоновой ошибки в отчёте до удаления изолированного профиля.
	t.Cleanup(func() {
		if t.Failed() {
			data, err := os.ReadFile(filepath.Join(options.LogPath, "uniedit.log"))
			if err == nil {
				t.Logf("desktop log:\n%s", data)
			}
		}
	})
	for i, name := range []string{"one.txt", "two.txt"} {
		path := filepath.Join(base, name)
		if err := os.WriteFile(path, []byte(strings.Repeat(name+"\n", 100+i)), 0600); err != nil {
			t.Fatal(err)
		}
		options.Startup.Paths = append(options.Startup.Paths, path)
	}
	h := startDesktop(t, options)
	h.wait("Opened")
	h.wait("Opened")
	for trial := range 10 {
		if !triggerAction(qt.FindFilesAction) {
			t.Fatal("find")
		}
		for deadline := time.Now().Add(4 * time.Second); ; {
			if !searchDialog("ERROR", 3, true, false, corpus) {
				t.Fatal("query")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("dialog")
			}
		}
		h.wait("SearchStarted")
		time.Sleep(time.Duration(20+trial*90) * time.Millisecond)
		started := time.Now()
		if !triggerAction(qt.CancelAction) {
			t.Fatal("cancel")
		}
		finished := h.wait("SearchFinished")
		t.Logf("trial=%d seconds=%.6f workers=%+v", trial, time.Since(started).Seconds(), finished.SearchWorkers)
		if finished.SearchCompleteness != "Cancelled" || time.Since(started) > time.Second {
			t.Fatal(finished)
		}
		for _, state := range finished.SearchWorkers {
			if state.Stalled || state.IO.ResourceBlocked {
				t.Fatal("Cancel retained I/O fence", state)
			}
		}
	}
}
