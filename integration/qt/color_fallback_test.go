//go:build integration

package qtprobe

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestColorFallbackAllModesFaultMatrix управляемо задерживает backend lex вызова
// до 100 UI проб, затем возвращает slow/error/отказ памяти. Production snapshot,
// cache, admission и native проекции настоящие; fault adapter не входит в CLI.
func TestColorFallbackAllModesFaultMatrix(t *testing.T) {
	for _, mode := range []document.Mode{document.Browse, document.EditFull, document.EditWindowed} {
		for _, fault := range []string{"slow", "error", "memory"} {
			t.Run(string(mode)+"/"+fault, func(t *testing.T) {
				base := localDesktopDir(t)
				path := filepath.Join(base, "fallback.json")
				text := "{\"number\":42,\"text\":\"ERROR\"}\n"
				options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
				if mode == document.Browse {
					options.Startup.Browse = true
				}
				if mode == document.EditWindowed {
					text = "{\"text\":\"" + strings.Repeat("a", 6<<20) + "ERROR\"}"
					options.MaxWorkingBytes = 32 << 20
				}
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
				entered, release := make(chan struct{}, 1), make(chan struct{})
				var released atomic.Bool
				var calls atomic.Int64
				unblock := func() {
					if released.CompareAndSwap(false, true) {
						close(release)
					}
				}
				t.Cleanup(unblock)
				options.StyleRunner = func(ctx context.Context, _ *worker.Pool, _ uint64, _ highlight.BaselineRequest, _ [32]byte, _ [5]*worker.RemoteFile) (highlight.BaselineReply, error) {
					calls.Add(1)
					entered <- struct{}{}
					select {
					case <-ctx.Done():
						return highlight.BaselineReply{}, ctx.Err()
					case <-release:
					}
					switch fault {
					case "slow":
						return highlight.BaselineReply{}, context.DeadlineExceeded
					case "memory":
						return highlight.BaselineReply{}, worker.ErrNoMemory
					default:
						return highlight.BaselineReply{}, highlight.ErrInvalid
					}
				}
				h := startDesktop(t, options)
				t.Cleanup(unblock) // Registered after drain: an early failure releases backend first.
				kind := "Opened"
				if mode == document.Browse {
					kind = "BrowseOpened"
				}
				opened := h.wait(kind)
				if opened.Mode != mode {
					t.Fatal("wrong mode", opened)
				}
				select {
				case <-entered:
				case <-time.After(8 * time.Second):
					t.Fatal("lex backend not entered")
				}
				if !watchStart() {
					t.Fatal("watch")
				}
				for sample := uint64(1); sample <= 100; sample++ {
					at := time.Now()
					token := uint64(30000) + sample
					if !tabScrollProbe(token, 0, 1) {
						t.Fatal("UI")
					}
					for uiProbeFinished() != token {
						if time.Since(at) > time.Second {
							t.Fatal("GUI blocked")
						}
						time.Sleep(time.Millisecond)
					}
					if time.Since(at) > 100*time.Millisecond {
						t.Fatal("UI >100ms")
					}
				}
				unblock()
				h.wait("StyleDisabled")
				visible := false
				for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
					if !sampleStyleDisabled() {
						t.Fatal("status")
					}
					time.Sleep(20 * time.Millisecond)
					if styleDisabledVisible() {
						visible = true
						break
					}
				}
				if !visible || maxGuiGapMS() > 1000 {
					t.Fatal("no reason or blocked GUI")
				}
				if !triggerAction(qt.FindAction) {
					t.Fatal("find")
				}
				for deadline := time.Now().Add(4 * time.Second); ; {
					if !searchDialog("ERROR", 1, true, false, "") {
						t.Fatal("query")
					}
					time.Sleep(20 * time.Millisecond)
					if dialogAnswered() {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("dialog")
					}
				}
				finished := h.wait("SearchFinished")
				if finished.SearchRows != 1 || finished.SearchMatches != 1 || finished.SearchCompleteness != "Completed" {
					t.Fatal("search blocked", finished)
				}
				if mode != document.Browse {
					if !typeCharacter(h.handle(), 'Z') {
						t.Fatal("edit")
					}
					h.wait("Edited")
					undone := h.action(qt.UndoAction, "Action")
					if undone.View.RootID != opened.View.RootID {
						t.Fatal("history changed")
					}
				} else {
					h.action(qt.SelectAllAction, "Action")
				}
				time.Sleep(100 * time.Millisecond)
				if calls.Load() != 1 {
					t.Fatal("automatic lex loop", calls.Load())
				}
				raw, err := os.ReadFile(path)
				if err != nil || string(raw) != text {
					t.Fatal("source changed", err)
				}
				h.stop()
				t.Logf("COLOR_MEASUREMENT {\"mode\":%q,\"fault\":%q,\"ui_samples\":100,\"lex_calls\":%d,\"max_gui_gap_ms\":%.6f}", mode, fault, calls.Load(), maxGuiGapMS())
			})
		}
	}
}
