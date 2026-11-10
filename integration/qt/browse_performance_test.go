//go:build integration

package qtprobe

import (
	"encoding/json"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"
)

// TestBrowseAcceptanceProfile измеряет настоящие Qt/worker действия на заданном
// полном fixture. Без env профиль не запускается; контроллер требует его markers.
func TestBrowseAcceptanceProfile(t *testing.T) {
	path := os.Getenv("UNIEDIT_BROWSE_FILE")
	if path == "" {
		t.Skip("явный приёмочный профиль")
	}
	expected, err := strconv.ParseUint(os.Getenv("UNIEDIT_BROWSE_ROWS"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	base := localDesktopDir(t)
	small := filepath.Join(base, "small.txt")
	if err = os.WriteFile(small, []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{small, path}}})
	h.timeout = 180 * time.Second
	h.wait("BrowseOpened")
	opened := h.wait("BrowseOpened")
	opening := time.Since(started).Seconds()
	if opening > 2 {
		t.Fatal("first readable screen >2s", opening)
	}
	if !watchStart() {
		t.Fatal("watch")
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
			t.Fatal("query missing")
		}
	}
	h.wait("SearchStarted")
	searchAt := time.Now()
	latencies := make([]float64, 0, 100)
	for sample := uint64(1); sample <= 100; sample++ {
		for draining := true; draining; {
			select {
			case e := <-h.events:
				if e.Kind == "Failed" || e.Kind == "SearchFinished" {
					t.Fatal("search ended before UI probes", e)
				}
			default:
				draining = false
			}
		}
		at := time.Now()
		token := 10000 + sample
		if !tabScrollProbe(token, int(sample%2), 1) {
			t.Fatal("probe")
		}
		for uiProbeFinished() != token {
			if time.Since(at) > time.Second {
				t.Fatal("GUI >1s")
			}
			time.Sleep(time.Millisecond)
		}
		latencies = append(latencies, float64(time.Since(at).Nanoseconds())/1e6)
		time.Sleep(5 * time.Millisecond)
	}
	finished := h.wait("SearchFinished")
	searchSeconds := time.Since(searchAt).Seconds()
	if finished.SearchRows != expected || finished.SearchMatches != expected || finished.SearchCompleteness != "Completed" {
		t.Fatal("incomplete search", finished)
	}
	ordered := append([]float64(nil), latencies...)
	sort.Float64s(ordered)
	if ordered[94] > 100 || maxGuiGapMS() > 1000 {
		t.Fatal("UI thresholds", ordered[94], maxGuiGapMS())
	}
	// Restore the large tab, then cancel an actually running original-line scan.
	if !tabScrollProbe(20000, 1, 1) {
		t.Fatal("activate")
	}
	for uiProbeFinished() != 20000 {
		time.Sleep(time.Millisecond)
	}
	if !triggerAction(qt.GoToLineAction) {
		t.Fatal("locate")
	}
	h.answer(1, "18446744073709551615")
	time.Sleep(50 * time.Millisecond)
	cancelAt := time.Now()
	if !triggerAction(qt.CancelAction) {
		t.Fatal("cancel")
	}
	h.wait("Cancelled")
	cancelSeconds := time.Since(cancelAt).Seconds()
	if cancelSeconds > 1 {
		t.Fatal("cancel >1s", cancelSeconds)
	}
	// The next UI operation and shutdown must work after readonly owner recovery.
	if !globalScroll(1000000) {
		t.Fatal("EOF")
	}
	moved := h.wait("Browsed")
	if moved.View.Viewport.Offset != uint64(info.Size()) || moved.Revision != opened.Revision {
		t.Fatal("EOF/revision", moved)
	}
	data, err := json.Marshal(struct {
		Bytes                                                      int64
		OpenSeconds, SearchSeconds, CancelSeconds, P95MS, MaxGapMS float64
		Rows                                                       uint64
		UIRawMS                                                    []float64
	}{info.Size(), opening, searchSeconds, cancelSeconds, ordered[94], maxGuiGapMS(), finished.SearchRows, latencies})
	if err != nil {
		t.Fatal(err)
	}
	h.stop()
	t.Log("BROWSE_MEASUREMENT", string(data))
}

// TestBrowseHundredMiBLineFarHit подтверждает полный поиск одной огромной строки,
// payload в scratch/store и переход к совпадению у EOF без полной QString.
func TestBrowseHundredMiBLineFarHit(t *testing.T) {
	path := os.Getenv("UNIEDIT_BROWSE_LONG_LINE")
	if path == "" {
		t.Skip("явный 100 МиБ профиль")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	base := localDesktopDir(t)
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}})
	h.timeout = 180 * time.Second
	opened := h.wait("BrowseOpened")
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
		t.Fatal("long line truncated", finished)
	}
	if !resultAction(finished.ResultSetID, 0, 0, 0) {
		t.Fatal("result")
	}
	moved := h.wait("ResultNavigated")
	if moved.DocumentID != opened.DocumentID || moved.Mode != opened.Mode || !moved.View.Selection.Active || moved.View.Selection.Range.Start.Offset != uint64(info.Size())-5 || moved.View.Selection.Range.End.Offset != uint64(info.Size()) {
		t.Fatal("wrong far hit", moved)
	}
	if !sampleBrowse() {
		t.Fatal("sample")
	}
	time.Sleep(20 * time.Millisecond)
	if browseBytes() > 256<<10 {
		t.Fatal("whole line materialized")
	}
	h.stop()
	t.Logf("LONG_LINE_MEASUREMENT {\"bytes\":%d,\"match_start\":%d,\"visible_utf8_bytes\":%d}", info.Size(), info.Size()-5, browseBytes())
}
