//go:build integration

package qtprobe

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestBrowseCopyBeyond16MiB проверяет полный clipboard >16 МиБ без усечения окна
// и без отказа, в том числе при пределе рабочего объёма меньше выделения.
func TestBrowseCopyBeyond16MiB(t *testing.T) {
	for _, limit := range []uint64{0, 16 << 20} {
		t.Run(map[bool]string{false: "unlimited", true: "limited"}[limit != 0], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "copy.log")
			expected := bytes.Repeat([]byte("content\n"), 18<<17)
			if err := os.WriteFile(path, expected, 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: limit, Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
			h.wait("BrowseOpened")
			h.action(qt.SelectAllAction, "Action")
			h.action(qt.CopyAction, "Action")
			if !checkClipboard(string(expected)) {
				t.Fatal("probe")
			}
			deadline := time.Now().Add(10 * time.Second)
			for !clipboardMatches() {
				if time.Now().After(deadline) {
					t.Fatal("truncated clipboard")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, expected) {
				t.Fatal("source changed", err)
			}
			h.stop()
		})
	}
}
