//go:build integration

package qtprobe

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestResultExportButtonsAndClipboard использует настоящие Qt кнопки/Save dialog,
// production coordinator и четыре worker. Oracle содержит полные строки/имена,
// выбранные несмежные row IDs и проверку сохранности исходника.
func TestResultExportButtonsAndClipboard(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "qt-result-export-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	path := filepath.Join(base, "исходный.log")
	text := "ERROR первый\nERROR второй\nERROR третий\n"
	if err = os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 128)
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
		timer := time.NewTimer(20 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" {
					t.Fatal(e)
				}
				if e.Kind == kind {
					return e
				}
			case <-timer.C:
				t.Fatal("event missing", kind)
			}
		}
	}
	// Initialized — внутренний barrier, не public Observe event.
	time.Sleep(100 * time.Millisecond)
	if !triggerAction(qt.FindFilesAction) {
		t.Fatal("find files")
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		if !searchDialog("ERROR", 3, true, false, base) {
			t.Fatal("query")
		}
		time.Sleep(25 * time.Millisecond)
		if dialogAnswered() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("query dialog")
		}
	}
	found := wait("SearchFinished")
	if found.SearchRows != 3 {
		t.Fatal(found)
	}
	// Даём виртуальной модели получить начальный preview; ID не извлекаются из текста.
	for deadline := time.Now().Add(3 * time.Second); ; {
		sampleResults()
		time.Sleep(20 * time.Millisecond)
		_, _, loaded := resultCounts()
		if loaded >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("preview")
		}
	}
	label, _ := json.Marshal(path)
	all := "# Неполный набор результатов\n" + string(label) + ":1\tERROR первый\n" + string(label) + ":2\tERROR второй\n" + string(label) + ":3\tERROR третий\n"
	selected := "# Неполный набор результатов\n" + string(label) + ":1\tERROR первый\n" + string(label) + ":3\tERROR третий\n"
	ranged := "# Неполный набор результатов\n" + string(label) + ":1\tERROR первый\n" + string(label) + ":2\tERROR второй\n" + string(label) + ":3\tERROR третий\n"
	for _, trial := range []struct {
		action     uint64
		name, want string
	}{{qt.ResultsExportAllAction, "all.txt", all}, {qt.ResultsExportSelectedAction, "selected.txt", selected}, {qt.ResultsExportRangeAction, "range.txt", ranged}} {
		if !exportResult(found.ResultSetID, trial.action, 0, 2) {
			t.Fatal("export button")
		}
		target := filepath.Join(base, trial.name)
		for deadline := time.Now().Add(3 * time.Second); ; {
			if !answerDialog(1, target) {
				t.Fatal("save answer")
			}
			time.Sleep(25 * time.Millisecond)
			if dialogAnswered() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("save dialog")
			}
		}
		wait("ExportQueued")
		finished := wait("ExportFinished")
		if finished.ResultSetID < 2 {
			t.Fatal(finished)
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != trial.want {
			t.Fatal("export bytes", string(data), err)
		}
	}
	if !exportResult(found.ResultSetID, qt.ResultsCopyAction, 0, 2) {
		t.Fatal("copy")
	}
	wait("ExportQueued")
	wait("ExportFinished")
	if !checkClipboard(selected) {
		t.Fatal("clipboard sample")
	}
	time.Sleep(30 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("clipboard bytes")
	}
	if !exportResult(found.ResultSetID, qt.ResultsCopyRangeAction, 1, 2) {
		t.Fatal("copy range")
	}
	wait("ExportQueued")
	wait("ExportFinished")
	if !checkClipboard("# Неполный набор результатов\n" + string(label) + ":2\tERROR второй\n" + string(label) + ":3\tERROR третий\n") {
		t.Fatal("range sample")
	}
	time.Sleep(30 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("range clipboard bytes")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != text {
		t.Fatal("source changed", err)
	}
	// No-clobber предлагает новый путь, сохраняя прежний файл и partial pin.
	answer := func(choice uint64, value string) {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Second); ; {
			if !answerDialog(choice, value) {
				t.Fatal("answer")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("dialog absent")
			}
		}
	}
	if !exportResult(found.ResultSetID, qt.ResultsExportAllAction, 0, 2) {
		t.Fatal("conflict export")
	}
	answer(1, filepath.Join(base, "all.txt"))
	wait("ExportQueued")
	wait("ExportFinished")
	answer(1, "")
	answer(1, filepath.Join(base, "retry.txt"))
	wait("ExportOffered")
	wait("ExportFinished")
	for _, name := range []string{"all.txt", "retry.txt"} {
		data, err := os.ReadFile(filepath.Join(base, name))
		if err != nil || string(data) != all {
			t.Fatal("no-clobber/retry bytes", name, err)
		}
	}
	if !triggerAction(qt.ExportRecoveryAction) {
		t.Fatal("discard conflicted export")
	}
	answer(2, "")
	wait("ExportRecovery")
	wait("ExportFinished")
	// Все pins Published освобождены: recovery меню не открывает диалог.
	if !triggerAction(qt.ExportRecoveryAction) {
		t.Fatal("recovery action")
	}
	wait("ExportRecovery")
}

// TestResultExportDesktopRestartAfterPanelClose закрывает панель и весь desktop
// после durable checkpoint, удаляет source, затем продолжает через startup dialog.
// Два независимых запуска coordinator/worker обязаны дать те же bytes без дублей.
func TestResultExportDesktopRestartAfterPanelClose(t *testing.T) {
	for _, trial := range []struct {
		name              string
		selected, discard bool
	}{{"all", false, false}, {"selected", true, false}, {"selected-discard", true, true}} {
		t.Run(trial.name, func(t *testing.T) {
			selected := trial.selected
			base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "qt-export-restart-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(base)
			path := filepath.Join(base, "large.log")
			long := "ERROR " + strings.Repeat("я", 4<<20)
			text := long + "\nERROR skip\nERROR last\n"
			if err = os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(base, "output.txt")
			// start создаёт новый pool/session owner; Observe содержит только счётчики.
			start := func(stopAtCheckpoint bool) (context.CancelFunc, <-chan app.DesktopEvent, <-chan error) {
				ctx, cancel := context.WithCancel(context.Background())
				events := make(chan app.DesktopEvent, 256)
				done := make(chan error, 1)
				go func() {
					done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Observe: func(e app.DesktopEvent) {
						events <- e
						if stopAtCheckpoint && e.Kind == "ExportCheckpoint" && e.Bytes >= 1<<20 {
							cancel()
						}
					}})
				}()
				return cancel, events, done
			}
			wait := func(events <-chan app.DesktopEvent, kind string) app.DesktopEvent {
				t.Helper()
				timer := time.NewTimer(40 * time.Second)
				defer timer.Stop()
				for {
					select {
					case e := <-events:
						if e.Kind == "Failed" {
							t.Fatal(e)
						}
						if e.Kind == kind {
							return e
						}
					case <-timer.C:
						t.Fatal("event", kind)
					}
				}
			}
			answer := func(choice uint64, value string) {
				t.Helper()
				for deadline := time.Now().Add(4 * time.Second); ; {
					if !answerDialog(choice, value) {
						t.Fatal("answer")
					}
					time.Sleep(20 * time.Millisecond)
					if dialogAnswered() {
						return
					}
					if time.Now().After(deadline) {
						t.Fatal("dialog absent")
					}
				}
			}
			stop, events, done := start(true)
			defer stop()
			time.Sleep(100 * time.Millisecond)
			if !triggerAction(qt.FindFilesAction) {
				t.Fatal("find")
			}
			for deadline := time.Now().Add(4 * time.Second); ; {
				searchDialog("ERROR", 3, true, false, base)
				time.Sleep(20 * time.Millisecond)
				if dialogAnswered() {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("search dialog")
				}
			}
			found := wait(events, "SearchFinished")
			if found.SearchRows != 3 {
				t.Fatal(found)
			}
			for deadline := time.Now().Add(4 * time.Second); ; {
				sampleResults()
				time.Sleep(20 * time.Millisecond)
				_, _, loaded := resultCounts()
				if loaded >= 3 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("preview")
				}
			}
			action := uint64(qt.ResultsExportAllAction)
			if selected {
				action = qt.ResultsExportSelectedAction
			}
			if !exportResult(found.ResultSetID, action, 0, 2) {
				t.Fatal("export")
			}
			answer(1, target)
			wait(events, "ExportQueued")
			if !exportResult(found.ResultSetID, qt.ResultsCloseAction, 0, 0) {
				t.Fatal("close panel")
			}
			wait(events, "ExportCheckpoint")
			select {
			case err := <-done:
				if err != nil {
					t.Fatal("first drain", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("first exit")
			}
			if _, err = os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("partial published", err)
			}
			if err = os.Remove(path); err != nil {
				t.Fatal(err)
			}
			stop, events, done = start(false)
			defer stop()
			choice := uint64(1)
			if trial.discard {
				choice = 2
			}
			answer(choice, "")
			wait(events, "ExportFinished")
			if trial.discard {
				if _, err = os.Stat(target); !os.IsNotExist(err) {
					t.Fatal("discard published", err)
				}
				paths, err := filepath.Glob(filepath.Join(base, ".uniedit-export-*"))
				if err != nil || len(paths) != 0 {
					t.Fatal("own partial retained", paths, err)
				}
				if !triggerAction(qt.ExportRecoveryAction) {
					t.Fatal("recovery after discard")
				}
				wait(events, "ExportRecovery")
				stop()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal("discard drain", err)
					}
				case <-time.After(20 * time.Second):
					t.Fatal("discard exit")
				}
				return
			}
			label, _ := json.Marshal(path)
			want := "# Неполный набор результатов\n" + string(label) + ":1\t" + long + "\n"
			if !selected {
				want += string(label) + ":2\tERROR skip\n"
			}
			want += string(label) + ":3\tERROR last\n"
			data, err := os.ReadFile(target)
			if err != nil || string(data) != want {
				t.Fatal("resumed bytes", len(data), len(want), err)
			}
			stop()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal("second drain", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("second exit")
			}
		})
	}
}
