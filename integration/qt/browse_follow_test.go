//go:build integration

package qtprobe

import (
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestBrowseFollowActualFileEvents проверяет production fd/path workers, split
// UTF-8/CRLF, независимую автопрокрутку, truncate/replace/missing и явный Stop.
func TestBrowseFollowActualFileEvents(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "follow.log")
	initial := []byte("first\nx\xf0\x9f")
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	sample := func() {
		t.Helper()
		if !sampleBrowse() {
			t.Fatal("sample")
		}
		time.Sleep(20 * time.Millisecond)
		if browseHandle() == 0 {
			t.Fatal("not Browse")
		}
	}
	sample()
	if browseBytes() != 7 {
		t.Fatal("partial scalar exposed", browseBytes())
	}
	h.action(qt.FollowAction, "Action")
	appendText := func(text string) {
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
	appendAt := time.Now()
	appendText("\x99\x82\nnext\r")
	h.wait("FollowAppend")
	latency := time.Since(appendAt).Seconds()
	if latency > 1 {
		t.Fatal("Follow >1s", latency)
	}
	t.Logf("FOLLOW_MEASUREMENT {\"case\":\"split-utf8\",\"seconds\":%.9f}", latency)
	sample()
	if browsePosition() != 0 {
		t.Fatal("implicit autoscroll")
	}
	h.action(qt.AutoScrollAction, "Action")
	appendAt = time.Now()
	appendText("\ntail")
	h.wait("FollowAppend")
	latency = time.Since(appendAt).Seconds()
	if latency > 1 {
		t.Fatal("Follow >1s", latency)
	}
	t.Logf("FOLLOW_MEASUREMENT {\"case\":\"split-crlf\",\"seconds\":%.9f}", latency)
	sample()
	if browsePosition() != 22 {
		t.Fatal("autoscroll", browsePosition())
	}
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	if !checkClipboard("first\nx🙂\nnext\r\ntail") {
		t.Fatal("copy")
	}
	time.Sleep(30 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("source copy not complete")
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	h.wait("FollowTruncated")
	sample()
	if browseBytes() != 0 {
		t.Fatal("old text survived truncate")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	h.wait("FollowMissing")
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	h.wait("FollowReplaced")
	sample()
	if browseBytes() != 11 {
		t.Fatal("wrong generation", browseBytes())
	}
	h.action(qt.FollowAction, "Action")
	appendText(" ignored")
	time.Sleep(600 * time.Millisecond)
	sample()
	if browseBytes() != 11 {
		t.Fatal("follow did not stop")
	}
}

// TestBrowsePrepareEditKeepsGlobalSelection переносит selection через SourceRoot
// → protected Editor, затем подтверждает ввод/undo без повторного открытия файла.
func TestBrowsePrepareEditKeepsGlobalSelection(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "prepare.txt")
	text := "zero\none\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	before := h.action(qt.SelectAllAction, "Action")
	after := h.action(qt.PrepareEditAction, "Action")
	if !before.View.Selection.Active || !after.View.Selection.Active || after.View.Selection.Range.End.Offset != uint64(len(text)) || after.View.Cursor.Offset != uint64(len(text)) {
		t.Fatal("selection lost", before, after)
	}
	if !typeCharacter(h.handle(), 'Z') {
		t.Fatal("input")
	}
	h.wait("Edited")
	h.action(qt.UndoAction, "Action")
	h.action(qt.SelectAllAction, "Action")
	h.action(qt.CopyAction, "Action")
	if !checkClipboard(text) {
		t.Fatal("probe")
	}
	time.Sleep(30 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("undo lost original")
	}
}

// TestBrowseMouseSelectionMapsUTF8AcrossRows проверяет настоящую мышь/Shift и
// полный clipboard диапазона с Unicode, не локальные пиксельные координаты.
func TestBrowseMouseSelectionMapsUTF8AcrossRows(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "mouse.txt")
	if err := os.WriteFile(path, []byte("ab🙂\ncd\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.wait("BrowseOpened")
	if !sampleBrowse() {
		t.Fatal("sample")
	}
	time.Sleep(20 * time.Millisecond)
	handle := browseHandle()
	if !browseClick(handle, 0, false) {
		t.Fatal("mouse")
	}
	first := h.wait("Action")
	if first.View.Cursor.Offset != 6 || first.View.Selection.Active {
		t.Fatal("Unicode cursor", first)
	}
	if !browseClick(handle, 1, true) {
		t.Fatal("shift")
	}
	second := h.wait("Action")
	selection := second.View.Selection
	if !selection.Active || selection.Range.Start.Offset != 6 || selection.Range.End.Offset != 9 {
		t.Fatal("global selection", second)
	}
	h.action(qt.CopyAction, "Action")
	if !checkClipboard("\ncd") {
		t.Fatal("copy")
	}
	time.Sleep(30 * time.Millisecond)
	if !clipboardMatches() {
		t.Fatal("wrong mouse range")
	}
}
