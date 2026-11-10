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

// TestBrowseSharedStylesAndMemoryFallback проверяет тот же production Lexilla,
// общие роли SourceRoot и отключение без цикла повторов/потери текста.
func TestBrowseSharedStylesAndMemoryFallback(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "styled"
		if fallback {
			name = "memory"
		}
		t.Run(name, func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "browse.json")
			text := "{\"number\":42}\n"
			if fallback {
				text = strings.Repeat(text, 100000)
			}
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}}
			if fallback {
				options.MaxWorkingBytes = 16 << 20
			}
			h := startDesktop(t, options)
			terminal := "Styled"
			if fallback {
				terminal = "StyleDisabled"
			}
			h.waitKinds("BrowseOpened", terminal)
			if fallback {
				deadline := time.Now().Add(3 * time.Second)
				visible := false
				for time.Now().Before(deadline) {
					if !sampleStyleDisabled() {
						t.Fatal("status")
					}
					time.Sleep(20 * time.Millisecond)
					if styleDisabledVisible() {
						visible = true
						break
					}
				}
				if !visible {
					t.Fatal("missing reason")
				}
				if !globalScroll(500000) {
					t.Fatal("scroll")
				}
				h.wait("Browsed")
				time.Sleep(300 * time.Millisecond)
				for len(h.events) > 0 {
					e := <-h.events
					if e.Kind == "StyleDisabled" || e.Kind == "Styled" {
						t.Fatal("automatic retry", e)
					}
				}
			} else {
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
