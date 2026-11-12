//go:build integration

package qtprobe

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktopTypingKeepsTextOrigin проверяет сдвиг всего текста, включая
// промежуточные Paint между клавишей и ACK; первой строкой служит неподвижный маркер.
func TestDesktopTypingKeepsTextOrigin(t *testing.T) {
	if style := os.Getenv("UNIEDIT_TEST_QT_STYLE"); style != "" && !originStyleSupported(style) {
		t.Fatalf("не найден проверяемый style plugin %q", style)
	}
	for _, gutter := range []bool{false, true} {
		t.Run(map[bool]string{false: "numbers", true: "line_commands"}[gutter], func(t *testing.T) {
			h := startTypingNew(t, localDesktopDir(t))
			if gutter {
				h.action(qt.LineCommandsAction, "LineCommandsVisibility")
			}
			handle := h.handle()
			seed := strings.Repeat("MMMMMM012345\n", 4)
			if !commitIME(handle, seed) {
				t.Fatal("seed")
			}
			h.wait("Edited")
			// Барьер дожидается завершения первоначального показа без изменения selection.
			h.action(qt.CopyAction, "Action")
			if !originStart(handle) {
				t.Fatal("origin watcher")
			}
			defer originStop()
			for deadline := time.Now().Add(time.Second); originField(9) == 0; {
				if time.Now().After(deadline) {
					t.Fatal("origin ready")
				}
				time.Sleep(time.Millisecond)
			}
			text := strings.Repeat("аЯ1", 10)
			if !typingStart(handle, text, 0, 50) {
				t.Fatal("typing")
			}
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for deadline := time.Now().Add(10 * time.Second); typingField(1) < 30; {
				if time.Now().After(deadline) {
					t.Fatal("typing progress")
				}
				select {
				case e := <-h.events:
					if e.Kind == "Failed" {
						t.Fatal(e)
					}
				case <-tick.C:
				}
			}
			h.action(qt.CopyAction, "Action")
			// Последний отложенный замер читает уже завершённый Paint.
			time.Sleep(50 * time.Millisecond)
			t.Logf("TEXT_ORIGIN paints=%d viewport_dx=%d text_dx=%d scroll_dx=%d raster_dx=%d raster_right_dx=%d raster_samples=%d missing=%d dpr=%d margin=%d", originField(0), originField(1), originField(2), originField(3), originField(4), originField(10), originField(5), originField(6), originField(7), originField(8))
			if originField(0) < 2 || originField(1) != 0 || originField(2) != 0 || originField(3) != 0 {
				t.Error("геометрия текста менялась при коротком вводе")
			}
			if runtime.GOOS == "windows" && (originField(5) < 2 || originField(4) != 0 || originField(10) != 0 || originField(6) != 0) {
				t.Error("экранный префикс текста смещался или пропадал")
			}
			originStop()
			h.clipboard(seed + text)
			h.stop()
		})
	}

}
