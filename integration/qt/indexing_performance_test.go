//go:build integration

package qtprobe

import (
	"encoding/json"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPairedIndexAcceptanceProfile выполняет один реальный A/B вариант открытия
// и двух полных поисков; индекс использует те же четыре production workers.
func TestPairedIndexAcceptanceProfile(t *testing.T) {
	path := os.Getenv("UNIEDIT_INDEX_FILE")
	if path == "" {
		t.Skip("явный A/B профиль")
	}
	indexed := os.Getenv("UNIEDIT_INDEX_WITH") == "1"
	base := localDesktopDir(t)
	started := time.Now()
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Index: indexed, Paths: []string{path}}})
	opened := h.wait("BrowseOpened")
	opening := time.Since(started).Seconds()
	var indexBytes uint64
	if indexed {
		for indexBytes == 0 {
			e := h.wait("IndexProgress")
			if e.DocumentID == opened.DocumentID {
				indexBytes = e.Bytes
			}
		}
	}
	times := make([]float64, 0, 2)
	for range 2 {
		at := time.Now()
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
		finished := h.wait("SearchFinished")
		duration := time.Since(at).Seconds()
		if finished.SearchRows != 1000000 || finished.SearchMatches != 1000000 || finished.SearchCompleteness != "Completed" {
			t.Fatal("wrong prefix", finished)
		}
		if duration > 30 {
			t.Fatal("SC004 >30s", duration)
		}
		times = append(times, duration)
	}
	if opening > 2 {
		t.Fatal("SC002 >2s", opening)
	}
	h.stop()
	raw, err := json.Marshal(struct {
		WithIndex     bool
		OpenSeconds   float64
		SearchSeconds []float64
		IndexBytes    uint64
	}{indexed, opening, times, indexBytes})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("INDEX_MEASUREMENT", string(raw))
}

// TestMeasuredIndexPolicyProfile принимает только сохранённые реальные A/B пробы,
// проверяет ≥5 пар и передаёт худшую фазу каждой пары production policy.
func TestMeasuredIndexPolicyProfile(t *testing.T) {
	path := os.Getenv("UNIEDIT_INDEX_POLICY_REPORT")
	if path == "" {
		t.Skip("нет реальных измерений")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	type probe struct {
		OpenSeconds   float64
		SearchSeconds []float64
		IndexBytes    uint64
	}
	var report struct {
		Pairs []struct{ Without, With probe }
	}
	if err = json.Unmarshal(data, &report); err != nil || len(report.Pairs) < 5 {
		t.Fatal("at least five real pairs", err)
	}
	policy := source.NewIndexPolicy()
	phases := []*source.IndexPolicy{source.NewIndexPolicy(), source.NewIndexPolicy(), source.NewIndexPolicy()}
	for _, pair := range report.Pairs {
		if len(pair.Without.SearchSeconds) != 2 || len(pair.With.SearchSeconds) != 2 || pair.With.IndexBytes == 0 || pair.Without.IndexBytes != 0 {
			t.Fatal("not a paired index probe")
		}
		without := []float64{pair.Without.OpenSeconds, pair.Without.SearchSeconds[0], pair.Without.SearchSeconds[1]}
		with := []float64{pair.With.OpenSeconds, pair.With.SearchSeconds[0], pair.With.SearchSeconds[1]}
		worst := 0
		for phase := range without {
			if without[phase] <= 0 || with[phase] <= 0 {
				t.Fatal("fake duration")
			}
			if with[phase]/without[phase] > with[worst]/without[worst] {
				worst = phase
			}
			if err = phases[phase].RecordPair(time.Duration(without[phase]*float64(time.Second)), time.Duration(with[phase]*float64(time.Second))); err != nil {
				t.Fatal(err)
			}
		}
		if err = policy.RecordPair(time.Duration(without[worst]*float64(time.Second)), time.Duration(with[worst]*float64(time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	state := policy.Snapshot()
	if state.MedianRatio > 1.05 && state.Allowed {
		t.Fatal("regressing background enabled")
	}
	phaseStates := make([]source.IndexPolicyState, 0, 3)
	for _, phase := range phases {
		phaseStates = append(phaseStates, phase.Snapshot())
	}
	policy.SetForeground(true)
	if policy.Snapshot().Allowed {
		t.Fatal("foreground not prioritized")
	}
	raw, err := json.Marshal(struct {
		Policy source.IndexPolicyState
		Phases []source.IndexPolicyState
	}{state, phaseStates})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("INDEX_POLICY_MEASUREMENT", string(raw))
}
