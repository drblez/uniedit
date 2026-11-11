//go:build integration

package qtprobe

import (
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBrowseSharedStylesWithoutMemoryRefusal проверяет тот же production Lexilla
// и общие роли SourceRoot. Предел рабочего объёма меньше оценки подсветки, но
// подсветка не отключается: допуска по памяти нет.
func TestBrowseSharedStylesWithoutMemoryRefusal(t *testing.T) {
	for _, limited := range []bool{false, true} {
		name := "unlimited"
		if limited {
			name = "limited"
		}
		t.Run(name, func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "browse.json")
			text := "{\"number\":42}\n"
			if limited {
				text = strings.Repeat(text, 100000)
			}
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}}
			if limited {
				options.MaxWorkingBytes = 16 << 20
			}
			h := startDesktop(t, options)
			h.waitKinds("BrowseOpened", "Styled")
			if !sampleBrowse() {
				t.Fatal("browse")
			}
			time.Sleep(20 * time.Millisecond)
			if !sampleStyle(browseHandle(), 10) {
				t.Fatal("style")
			}
			time.Sleep(20 * time.Millisecond)
			if got := sampledStyle(); got != uint64(highlight.Number) {
				t.Fatal("role", got)
			}
			h.action(qt.SelectAllAction, "Action")
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != text {
				t.Fatal("text changed", err)
			}
			h.stop()
		})
	}
}
