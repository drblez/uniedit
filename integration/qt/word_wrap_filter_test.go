//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestWordWrapFilteredPageEdge проверяет продолжение одной видимой строки
// через границу фильтрованной проекции. t владеет изолированными данными обоих режимов.
func TestWordWrapFilteredPageEdge(t *testing.T) {
	for _, browse := range []bool{false, true} {
		t.Run(map[bool]string{false: "Windowed", true: "Browse"}[browse], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "filtered-long.txt")
			text := strings.Repeat("ж🙂", 180000)
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: browse, Paths: []string{path}}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			h.wait(kind)
			h.action(qt.WrapAction, "WrapChanged")
			filterQuery(t, h, qt.OnlyAction, "ж")
			state := wrapState(t, 650)
			if state[2] != 2 || state[3] > 256<<10 {
				t.Fatal("filter wrap/page", state)
			}
			if !positionView(state[1], state[3], state[3], 0, 0) {
				t.Fatal("position")
			}
			time.Sleep(30 * time.Millisecond)
			if !navigationKey(state[1], 0x01000015, 0x02000000) {
				t.Fatal("ShiftDown")
			}
			var event app.DesktopEvent
			for {
				event = h.wait("Action")
				if event.Action == qt.NavigateAction {
					break
				}
			}
			if event.View.Cursor.Offset <= state[3] || !event.View.Selection.Active || event.View.Selection.Range.Start.Offset != state[3] {
				t.Fatal("filtered edge/anchor", event, state)
			}
			h.action(qt.ResetFilterAction, "FilterApplied")
			if got := wrapState(t, 0); got[2] != 2 {
				t.Fatal("RESET lost wrap", got)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != text {
				t.Fatal("file changed", err)
			}
			h.stop()
		})
	}
}

// TestWordWrapToggleInsideFilter проверяет оба порядка включения: фильтр →
// перенос и перенос → RESET. t контролирует неизменность скрытого текста и bounded layout.
func TestWordWrapToggleInsideFilter(t *testing.T) {
	for _, browse := range []bool{false, true} {
		t.Run(map[bool]string{false: "Editor", true: "Browse"}[browse], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "toggle-filter.txt")
			text := strings.Repeat("ж🙂", 180000) + "\nhidden\n"
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: browse, Paths: []string{path}}})
			kind := "Opened"
			if browse {
				kind = "BrowseOpened"
			}
			h.wait(kind)
			filterQuery(t, h, qt.OnlyAction, "ж")
			var length uint64
			for _, enabled := range []bool{true, false, true} {
				h.action(qt.WrapAction, "WrapChanged")
				state := wrapState(t, 650)
				if enabled {
					if state[2] != 2 || state[3] > 256<<10 {
						t.Fatal("filter toggle expanded root", state)
					}
					if length != 0 && state[3] != length {
						t.Fatal("toggle changed filtered page", state, length)
					}
					length = state[3]
				} else if state[2] != 0 {
					t.Fatal("disable in filter", state)
				}
			}
			h.action(qt.ResetFilterAction, "FilterApplied")
			if state := wrapState(t, 0); state[2] != 2 || state[3] > 256<<10 {
				t.Fatal("RESET restored unbounded wrapped Full", state)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != text {
				t.Fatal("hidden text changed", err)
			}
			h.stop()
		})
	}
}
