//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestPagingKeepsLocalDocumentAndSwitchesWholePages измеряет 100 реальных PageDown
// и переходы назад в Windowed. Обычные стрелки не меняют Document; смена окна
// сохраняет root/history и не оставляет цикл на первой/последней странице.
func TestPagingKeepsLocalDocumentAndSwitchesWholePages(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "paging.txt")
	text := strings.Repeat(strings.Repeat("x", 255)+"\n", 16000)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: 16 << 20, Startup: app.StartupOptions{Paths: []string{path}}})
	opened := h.wait("Opened")
	if opened.Mode != document.EditWindowed {
		t.Fatal(opened)
	}
	handle := h.handle()
	pointer := func() uint64 {
		t.Helper()
		if !sampleNativeDocument(handle) {
			t.Fatal("probe")
		}
		end := time.Now().Add(time.Second)
		for time.Now().Before(end) {
			if p := nativeDocument(); p != 0 {
				return p
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("нет pointer Document")
		return 0
	}
	move := func(key uint32) app.DesktopEvent {
		t.Helper()
		if !navigationKey(handle, key, 0) {
			t.Fatal("key")
		}
		e := h.wait("Action")
		if e.Revision != opened.Revision || e.View.RootID != opened.View.RootID {
			t.Fatal("navigation edited root", e)
		}
		return e
	}
	first := pointer()
	for i := 0; i < 3; i++ {
		move(0x01000015)
		if pointer() != first {
			t.Fatal("локальная стрелка пересоздала Document")
		}
	}
	var samples []float64
	var switches int
	previous := first
	var last app.DesktopEvent
	for i := 0; i < 100; i++ {
		start := time.Now()
		last = move(0x01000017)
		samples = append(samples, float64(time.Since(start))/float64(time.Millisecond))
		p := pointer()
		if p != previous {
			switches++
		}
		previous = p
	}
	if switches < 2 || last.View.Cursor.Offset < 256<<10 {
		t.Fatal("страницы не перелистывались", switches, last)
	}
	sort.Float64s(samples)
	p95, max := samples[94], samples[99]
	t.Logf("PAGING_METRICS samples=100 switches=%d p95_ms=%.3f max_ms=%.3f", switches, p95, max)
	if p95 > 100 || max > 1000 {
		t.Fatal("не выполнен бюджет навигации", p95, max)
	}
	before := last.View.Cursor.Offset
	for i := 0; i < 10; i++ {
		last = move(0x01000016)
	}
	if last.View.Cursor.Offset >= before {
		t.Fatal("PageUp не движется назад")
	}
	h.stop()
}
