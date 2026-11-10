//go:build integration

package qtprobe

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestDesktopOpensCLIAndDropWithRealWorkersAndKeepsTabsAfterFileErrors(t *testing.T) {
	workerPath := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(workerPath) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original, alias := filepath.Join(base, "файл.txt"), filepath.Join(base, "alias.txt")
	raw := []byte("первая🙂\r\nвторая\n")
	if err = os.WriteFile(original, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(original, alias); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(base, "invalid.txt")
	if err = os.WriteFile(broken, []byte{0xff, 0x90}, 0600); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(base, "ещё.txt")
	if err = os.WriteFile(next, []byte("ещё один файл\n"), 0600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(base, "empty.txt")
	if err = os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observed := make(chan app.DesktopEvent, 32)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, WorkerExecutable: workerPath, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{ReadOnly: true, Paths: []string{original, alias, broken, filepath.Join(base, "missing"), empty}}, Observe: func(event app.DesktopEvent) { observed <- event }})
	}()
	stopped := false
	defer func() {
		if !stopped {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(8 * time.Second):
				t.Error("desktop owner не остановлен")
			}
		}
	}()
	receive := func(kind string) app.DesktopEvent {
		t.Helper()
		for {
			select {
			case event := <-observed:
				if event.Kind == "BrowseReady" || event.Kind == "Preparing" || event.Kind == "Protected" || event.Kind == "ProtectionLagging" || event.Kind == "Browsed" || event.Kind == "FollowTick" {
					continue
				}
				if event.Kind != kind {
					t.Fatal("ожидалось", kind, "получено", event.Kind)
				}
				return event
			case err := <-done:
				stopped = true
				t.Fatal("desktop завершился раньше", err)
			case <-time.After(15 * time.Second):
				t.Fatal("событие не получено", kind)
			}
			return app.DesktopEvent{}
		}
	}
	first := receive("Opened")
	if first.DocumentID == 0 || !first.ReadOnly || first.Mode != document.EditFull || first.Bytes != uint64(len(raw)) {
		t.Fatal(first)
	}
	duplicate := receive("Activated")
	if duplicate.DocumentID != first.DocumentID {
		t.Fatal("дубликат открыл отдельный буфер", duplicate)
	}
	// Файл с недопустимыми байтами открывается без потерь (docs/editor.md),
	// поэтому ошибкой файла остаётся только отсутствующий путь.
	invalid := receive("Opened")
	if invalid.DocumentID == first.DocumentID || invalid.Bytes != 2 {
		t.Fatal("файл с недопустимыми байтами", invalid)
	}
	receive("Failed")
	waitTabs := func(want int) {
		t.Helper()
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			if !sampleTabs() {
				t.Fatal("проба tabs не поставлена")
			}
			time.Sleep(10 * time.Millisecond)
			if tabCount() == want {
				return
			}
		}
		t.Fatal("число вкладок", tabCount(), "вместо", want)
	}
	zero := receive("Opened")
	if zero.Bytes != 0 {
		t.Fatal("пустой файл не пуст", zero)
	}
	waitTabs(3)
	if !dropLocal(next) {
		t.Fatal("drop не поставлен")
	}
	second := receive("Opened")
	if second.DocumentID == first.DocumentID {
		t.Fatal(second)
	}
	waitTabs(4)
	if !closeTab(0) {
		t.Fatal("close tab не поставлен")
	}
	closed := receive("Closed")
	if closed.DocumentID != first.DocumentID {
		t.Fatal(closed)
	}
	waitTabs(3)
	cancel()
	receive("Stopped")
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("shutdown не подтверждён")
	}
	waitTabs(0)
}
