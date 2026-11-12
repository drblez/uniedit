//go:build integration

package qtprobe

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktopSearchScopesUseDirtyBuffersAndDiskIndependently проходит настоящий
// Qt query→actor→четыре worker→durable store→ленивую Qt model. Вторая вкладка
// изменена без Save: Current/Opened видят dirty текст, Files читает только диск.
func TestDesktopSearchScopesUseDirtyBuffersAndDiskIndependently(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "search-scopes-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	paths := []string{filepath.Join(base, "first.log"), filepath.Join(base, "second.log")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("disk ERROR\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 128)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Startup: app.StartupOptions{Paths: paths}, Observe: func(e app.DesktopEvent) { events <- e }})
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(8 * time.Second):
			t.Error("search drain")
		}
	}()
	var pending []app.DesktopEvent
	wait := func(kind string, action uint64) app.DesktopEvent {
		t.Helper()
		deadline := time.NewTimer(25 * time.Second)
		defer deadline.Stop()
		// Этот сценарий намеренно меняет открытые файлы. Как пользователь
		// Notepad++, отклоняем внешнее уведомление и сохраняем dirty buffer.
		notifications := time.NewTicker(20 * time.Millisecond)
		defer notifications.Stop()
		for {
			for index, e := range pending {
				if e.Kind == kind && (action == 0 || e.Action == action) {
					pending = append(pending[:index], pending[index+1:]...)
					return e
				}
			}
			select {
			case <-notifications.C:
				if !cancelExternalDialog() {
					t.Fatal("external dialog probe")
				}
			case e := <-events:
				if e.Kind == "Failed" && kind != "Failed" {
					t.Fatal("action failure", e)
				}
				pending = append(pending, e)
			case <-deadline.C:
				t.Fatal("нет события", kind, pending)
			}
		}
	}
	wait("Opened", 0)
	wait("Opened", 0)
	if !sampleEditor() {
		t.Fatal("sample")
	}
	time.Sleep(25 * time.Millisecond)
	if !triggerAction(qt.SelectAllAction) {
		t.Fatal("select all")
	}
	wait("Action", qt.SelectAllAction)
	if !putClipboard("dirty ERROR ERROR\nanother ERROR") {
		t.Fatal("clipboard")
	}
	time.Sleep(25 * time.Millisecond)
	if !triggerAction(qt.PasteAction) {
		t.Fatal("paste")
	}
	wait("Edited", 0)
	var lastID uint64
	var setIDs []uint64
	for _, trial := range []struct {
		scope         int
		pattern       string
		regexp        bool
		rows, matches uint64
	}{
		{1, "ERROR", false, 2, 3}, {2, "ERROR", false, 3, 4}, {3, "ERROR", false, 2, 2}, {1, `(?P<word>ERROR)`, true, 2, 3},
	} {
		action := uint64(qt.FindAction)
		if trial.scope == 3 {
			action = qt.FindFilesAction
		}
		if !triggerAction(action) {
			t.Fatal("find")
		}
		answered := false
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			if !searchDialog(trial.pattern, trial.scope, true, trial.regexp, base) {
				t.Fatal("query")
			}
			time.Sleep(25 * time.Millisecond)
			if dialogAnswered() {
				answered = true
				break
			}
		}
		if !answered {
			t.Fatal("dialog missing")
		}
		kind := "Action"
		if action == qt.FindFilesAction {
			kind = "SearchStarted"
		}
		wait(kind, action)
		completed := wait("SearchFinished", 0)
		if completed.ResultSetID <= lastID || completed.SearchRows != trial.rows || completed.SearchMatches != trial.matches {
			t.Fatal(trial, completed)
		}
		lastID = completed.ResultSetID
		setIDs = append(setIDs, lastID)
	}
	// Find Next использует сохранённый regexp и глобальный cursor без нового диалога.
	if !positionView(editorHandle(), 0, 0, 0, 0) {
		t.Fatal("cursor")
	}
	time.Sleep(25 * time.Millisecond)
	for _, start := range []uint64{6, 12} {
		if !triggerAction(qt.FindNextAction) {
			t.Fatal("regexp next")
		}
		e := wait("Action", qt.FindNextAction)
		if !e.View.Selection.Active || e.View.Selection.Range.Start.Offset != start || e.View.Selection.Range.End.Offset != start+5 {
			t.Fatal("regexp selection", e)
		}
	}
	loaded := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if !sampleResults() {
			t.Fatal("model sample")
		}
		time.Sleep(25 * time.Millisecond)
		sets, rows, pages := resultCounts()
		if sets == 4 && rows == 9 && pages >= 2 {
			loaded = true
			break
		}
	}
	if !loaded {
		sets, rows, pages := resultCounts()
		t.Fatal("result models", sets, rows, pages)
	}
	// Неподдерживаемый lookbehind не создаёт новый набор и не начинает обход.
	if !triggerAction(qt.FindAction) {
		t.Fatal("invalid regexp action")
	}
	answered := false
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if !searchDialog(`(?<=ERROR)x`, 1, true, true, "") {
			t.Fatal("invalid regexp dialog")
		}
		time.Sleep(25 * time.Millisecond)
		if dialogAnswered() {
			answered = true
			break
		}
	}
	if !answered {
		t.Fatal("invalid regexp dialog missing")
	}
	wait("Failed", qt.FindAction)
	if !sampleResults() {
		t.Fatal("invalid regexp sets")
	}
	time.Sleep(25 * time.Millisecond)
	if sets, rows, _ := resultCounts(); sets != 4 || rows != 9 {
		t.Fatal("invalid regexp created a set", sets, rows)
	}
	for _, path := range paths {
		bytes, err := os.ReadFile(path)
		if err != nil || string(bytes) != "disk ERROR\n" {
			t.Fatal("поиск изменил диск", err)
		}
	}
	// Два разных совпадения исходной строки доступны независимо от preview.
	for _, trial := range []struct {
		row, match, start uint64
		method            int
	}{{0, 1, 12, 0}, {1, 0, 26, 1}, {0, 0, 6, 0}} {
		t.Log("navigation", setIDs[0], trial)
		if !resultAction(setIDs[0], trial.row, trial.match, trial.method) {
			t.Fatal("result action")
		}
		e := wait("ResultNavigated", 0)
		if !e.View.Selection.Active || e.View.Selection.Range.Start.Offset != trial.start || e.View.Selection.Range.End.Offset != trial.start+5 {
			t.Fatal("exact range", trial, e)
		}
	}
	if !triggerAction(qt.SelectAllAction) {
		t.Fatal("select dirty")
	}
	wait("Action", qt.SelectAllAction)
	if !putClipboard("fresh ERROR") {
		t.Fatal("fresh clipboard")
	}
	time.Sleep(25 * time.Millisecond)
	if !triggerAction(qt.PasteAction) {
		t.Fatal("fresh paste")
	}
	wait("Edited", 0)
	answerStale := func(choice uint64) {
		t.Helper()
		answered := false
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			if !answerStaleDialog(choice) {
				t.Fatal("stale dialog")
			}
			time.Sleep(25 * time.Millisecond)
			if staleDialogAnswered() {
				answered = true
				break
			}
		}
		if !answered {
			t.Fatal("stale dialog missing")
		}
	}
	if !resultAction(setIDs[0], 0, 0, 0) {
		t.Fatal("stale result")
	}
	answerStale(0)
	wait("ResultStale", 0)
	if !resultAction(setIDs[0], 0, 0, 0) {
		t.Fatal("stale repeat")
	}
	answerStale(1)
	wait("SearchStarted", 0)
	fresh := wait("SearchFinished", 0)
	if fresh.ResultSetID <= lastID || fresh.SearchRows != 1 || fresh.SearchMatches != 1 {
		t.Fatal("fresh rerun", fresh)
	}
	lastID = fresh.ResultSetID
	// Внешнее изменение диска не ведёт к устаревшему offset и не заменяет dirty buffer.
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("changed ERROR\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !resultAction(setIDs[2], 0, 0, 0) {
		t.Fatal("stale disk result")
	}
	answerStale(0)
	wait("ResultStale", 0)
	if !resultAction(setIDs[2], 0, 0, 2) {
		t.Fatal("repeat button")
	}
	wait("SearchStarted", 0)
	fresh = wait("SearchFinished", 0)
	if fresh.ResultSetID <= lastID || fresh.SearchRows != 2 || fresh.SearchMatches != 2 {
		t.Fatal("disk repeat", fresh)
	}
	if !sampleResults() {
		t.Fatal("retained old sets")
	}
	time.Sleep(25 * time.Millisecond)
	if sets, rows, _ := resultCounts(); sets != 6 || rows != 12 {
		t.Fatal("repeat overwrote old result", sets, rows)
	}
}
