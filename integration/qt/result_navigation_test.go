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
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestResultNavigationOpensUnopenedUTF16File проверяет global FindFiles без вкладок,
// открытие точной версии из ledger и перевод UTF-8 результатов в raw UTF-16 pieces.
func TestResultNavigationOpensUnopenedUTF16File(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "result-open-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	encoder, err := source.NewEncoder(document.UTF16BE, true)
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err = encoder.Feed(t.Context(), []byte("🙂 ERROR ERROR\r\n"), true, func(data []byte) error { raw = append(raw, data...); return nil }); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(base, "unicode.log"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 64)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Observe: func(e app.DesktopEvent) { events <- e }})
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(8 * time.Second):
			t.Error("drain")
		}
	}()
	wait := func(kind string) app.DesktopEvent {
		t.Helper()
		deadline := time.NewTimer(20 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" {
					t.Fatal(e)
				}
				if e.Kind == kind {
					return e
				}
			case <-deadline.C:
				t.Fatal("event missing", kind)
			}
		}
	}
	// GlobalActions включает FindFiles даже при пустом сеансе.
	time.Sleep(100 * time.Millisecond)
	if !triggerAction(qt.FindFilesAction) {
		t.Fatal("global files")
	}
	answered := false
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if !searchDialog("ERROR", 3, true, false, base) {
			t.Fatal("query")
		}
		time.Sleep(25 * time.Millisecond)
		if dialogAnswered() {
			answered = true
			break
		}
	}
	if !answered {
		t.Fatal("query missing")
	}
	finished := wait("SearchFinished")
	if finished.SearchRows != 1 || finished.SearchMatches != 2 {
		t.Fatal(finished)
	}
	for _, trial := range []struct{ match, start uint64 }{{0, 6}, {1, 18}} {
		if !resultAction(finished.ResultSetID, 0, trial.match, 0) {
			t.Fatal("navigate")
		}
		e := wait("ResultNavigated")
		if e.DocumentID == 0 || !e.View.Selection.Active || e.View.Selection.Range.Start.Offset != trial.start || e.View.Selection.Range.End.Offset != trial.start+10 {
			t.Fatal("UTF-16 span", trial, e)
		}
	}
	bytes, err := os.ReadFile(filepath.Join(base, "unicode.log"))
	if err != nil || string(bytes) != string(raw) {
		t.Fatal("navigation changed file", err)
	}
}
