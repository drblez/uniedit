//go:build integration

package qtprobe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestFilterAcceptanceProfile выполняет весь GUI pipeline на явном полном
// synthetic fixture. Без env профиль не считается запущенной приёмкой.
func TestFilterAcceptanceProfile(t *testing.T) {
	path := os.Getenv("UNIEDIT_FILTER_FILE")
	if path == "" {
		t.Skip("явный профиль фильтра")
	}
	rows, err := strconv.ParseUint(os.Getenv("UNIEDIT_FILTER_ROWS"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	alternate := os.Getenv("UNIEDIT_FILTER_ALTERNATE") == "1"
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	base := localDesktopDir(t)
	small := filepath.Join(base, "small.txt")
	if err = os.WriteFile(small, []byte("small\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{small, path}}})
	h.timeout = 10 * time.Minute
	h.wait("BrowseOpened")
	opened := h.wait("BrowseOpened")
	if !watchStart() {
		t.Fatal("watch")
	}
	start := time.Now()
	beginFilterQuery(t, h, qt.OnlyAction, "ERROR")
	latencies := make([]float64, 0, 100)
	for sample := uint64(1); sample <= 100; sample++ {
		token := 40000 + sample
		at := time.Now()
		if !tabScrollProbe(token, int(sample%2), 1) {
			t.Fatal("UI probe")
		}
		for uiProbeFinished() != token {
			if time.Since(at) > time.Second {
				t.Fatal("UI >1s")
			}
			time.Sleep(time.Millisecond)
		}
		latencies = append(latencies, float64(time.Since(at).Nanoseconds())/1e6)
		time.Sleep(5 * time.Millisecond)
	}
	first := h.wait("FilterApplied")
	firstSeconds := time.Since(start).Seconds()
	if first.SearchRows != rows || first.Revision != opened.Revision {
		t.Fatal("ONLY", first)
	}
	tabScrollProbe(41000, 1, 0)
	for uiProbeFinished() != 41000 {
		time.Sleep(time.Millisecond)
	}
	triggerAction(qt.ContextAction)
	h.answer(1, "3")
	expanded := h.wait("FilterApplied")
	expectedContext := rows + 3
	if alternate {
		expectedContext = uint64(info.Size()/1024) + 1
	}
	if expanded.SearchRows != expectedContext || expanded.Revision != opened.Revision {
		t.Fatal("CONTEXT", expanded)
	}
	second := filterQuery(t, h, qt.OnlyAction, "A")
	if second.SearchRows != expectedContext {
		t.Fatal("intersection", second)
	}
	excludedPattern := "ERROR"
	expectedExcluded := uint64(3)
	if alternate {
		excludedPattern = "INFO"
		expectedExcluded = rows + 1
	}
	excluded := filterQuery(t, h, qt.ExcludeAction, excludedPattern)
	if excluded.SearchRows != expectedExcluded || excluded.Revision != opened.Revision {
		t.Fatal("EXCLUDE", excluded)
	}
	empty := filterQuery(t, h, qt.OnlyAction, "ABSENT-FILTER-PROBE")
	if empty.SearchRows != 0 || empty.Revision != opened.Revision {
		t.Fatal("empty", empty)
	}
	reset := h.action(qt.ResetFilterAction, "FilterApplied")
	if reset.Revision != opened.Revision {
		t.Fatal("RESET", reset)
	}
	beginFilterQuery(t, h, qt.OnlyAction, "ABSENT-FILTER-PROBE")
	h.wait("FilterProgress")
	cancelAt := time.Now()
	triggerAction(qt.CancelAction)
	h.wait("Cancelled")
	cancelSeconds := time.Since(cancelAt).Seconds()
	if cancelSeconds > 1 {
		t.Fatal("Cancel >1s", cancelSeconds)
	}
	sort.Float64s(latencies)
	if latencies[94] > 100 || maxGuiGapMS() > 1000 {
		t.Fatal("UI threshold", latencies[94], maxGuiGapMS())
	}
	measured := struct {
		Bytes                                        int64
		Rows, ContextRows, ExcludedRows              uint64
		FirstSeconds, CancelSeconds, P95MS, MaxGapMS float64
	}{info.Size(), rows, expectedContext, expectedExcluded, firstSeconds, cancelSeconds, latencies[94], maxGuiGapMS()}
	encoded, _ := json.Marshal(measured)
	t.Log("FILTER_MEASUREMENT", string(encoded))
	h.stop()
}
