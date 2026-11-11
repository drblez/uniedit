//go:build integration

package qtprobe

import (
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestShowLogOpensEditorLogInBrowse проверяет, что «Справка → Журнал редактора»
// без открытого документа открывает uniedit.log на просмотр, пока в него идёт запись.
func TestShowLogOpensEditorLogInBrowse(t *testing.T) {
	base := localDesktopDir(t)
	logs := filepath.Join(base, "logs")
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), LogPath: logs})
	// GlobalActions включает ShowLog при пустом сеансе; Initialized — внутренний barrier.
	time.Sleep(100 * time.Millisecond)
	if !triggerAction(qt.ShowLogAction) {
		t.Fatal("show log")
	}
	if opened := h.wait("BrowseOpened"); opened.Mode != document.Browse || opened.Bytes == 0 {
		t.Fatal("журнал не открыт на просмотр", opened)
	}
}
