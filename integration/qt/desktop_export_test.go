//go:build integration

package qtprobe

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestClipboardResourceRefusalExportsWholeSelectionWithoutCut использует бюджет
// RAM операции, чтобы clipboard не помещался; экспорт остаётся потоковым и не
// разрешает Cut удалить оригинал или заменить прежний системный clipboard.
func TestClipboardResourceRefusalExportsWholeSelectionWithoutCut(t *testing.T) {
	local := os.Getenv("UNIEDIT_TEST_LOCAL_DIR")
	base, err := os.MkdirTemp(local, "clipboard-export-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	path := filepath.Join(base, "source.txt")
	data := bytes.Repeat([]byte("abcde"), 1<<20)
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 32)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), MaxWorkingBytes: 16 << 20, Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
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
				t.Error("drain")
			}
		}
	}()
	wait := func(kind string) {
		t.Helper()
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" {
					t.Fatal("failure", e)
				}
				if e.Kind == kind {
					return
				}
			case <-timer.C:
				t.Fatal("timeout", kind)
			}
		}
	}
	answer := func(choice uint64, text string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if !answerDialog(choice, text) {
				t.Fatal("dialog probe")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				return
			}
		}
		t.Fatal("диалог не появился")
	}
	wait("Opened")
	if !putClipboard("old clipboard") {
		t.Fatal("clipboard")
	}
	time.Sleep(20 * time.Millisecond)
	if !triggerAction(qt.SelectAllAction) {
		t.Fatal("select")
	}
	wait("Action")
	if !triggerAction(qt.CutAction) {
		t.Fatal("cut")
	}
	answer(1, "")
	target := filepath.Join(base, "export.txt")
	answer(1, target)
	wait("Action")
	raw, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(raw, data) {
		t.Fatal("экспорт не полный", len(raw), err)
	}
	if !checkClipboard("old clipboard") {
		t.Fatal("clipboard")
	}
	time.Sleep(20 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("clipboard изменился при отказе ресурса")
	}
	if !triggerAction(qt.SaveAction) {
		t.Fatal("save")
	}
	wait("Action")
	raw, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, data) {
		t.Fatal("Cut удалил исходный root", len(raw), err)
	}
	cancel()
	select {
	case err = <-done:
		stopped = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("drain")
	}
}
