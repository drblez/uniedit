//go:build integration

package qtprobe

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestSearchSC004MeasuredStoreAndUI запускается внешним сценарием с проверенным
// corpus из одного файла. Измеряет полный production поиск/создание store и
// настоящий preview, не подменяя million-row набор тестовым sink.
func TestSearchSC004MeasuredStoreAndUI(t *testing.T) {
	corpus := os.Getenv("UNIEDIT_SEARCH_CORPUS_DIR")
	if corpus == "" {
		t.Skip("только scripts/scenarios/search.py")
	}
	expected, err := strconv.ParseUint(os.Getenv("UNIEDIT_SEARCH_EXPECTED_ROWS"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	sets := uint64(1)
	if value := os.Getenv("UNIEDIT_SEARCH_SETS"); value != "" {
		sets, err = strconv.ParseUint(value, 10, 64)
		if err != nil || sets == 0 {
			t.Fatal("sets", err)
		}
	}
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "search-measure-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state")}
	uiProbes := os.Getenv("UNIEDIT_SEARCH_UI_PROBES") == "1"
	startupDocs := uiProbes || os.Getenv("UNIEDIT_SEARCH_SMALL_DOCS") == "1"
	if startupDocs {
		for i := range 2 {
			path := filepath.Join(base, fmt.Sprintf("small-%d.txt", i))
			if err = os.WriteFile(path, []byte(strings.Repeat("small fixture line\n", 1000)), 0600); err != nil {
				t.Fatal(err)
			}
			options.Startup.Paths = append(options.Startup.Paths, path)
		}
	}
	h := startDesktop(t, options)
	h.timeout = 30 * time.Minute
	if startupDocs {
		h.wait("Opened")
		h.wait("Opened")
	}
	time.Sleep(100 * time.Millisecond)
	for trial := uint64(0); trial < sets; trial++ {
		if !watchStart() {
			t.Fatal("GUI watch")
		}
		started := time.Now()
		if !triggerAction(qt.FindFilesAction) {
			t.Fatal("find files")
		}
		for deadline := time.Now().Add(4 * time.Second); ; {
			if !searchDialog("ERROR", 3, true, false, corpus) {
				t.Fatal("query")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("query dialog")
			}
		}
		if uiProbes {
			latencies := make([]float64, 0, 100)
			for sample := uint64(0); sample < 100; sample++ {
				// Все 100 проб должны предшествовать terminal search event.
				for draining := true; draining; {
					select {
					case event := <-h.events:
						if event.Kind == "Failed" || event.Kind == "SearchFinished" {
							t.Fatal("background ended before 100 UI probes", sample, event)
						}
					default:
						draining = false
					}
				}
				at := time.Now()
				token := (trial+1)*1000 + sample + 1
				delta := 1
				if sample/2%2 != 0 {
					delta = -1
				}
				if !tabScrollProbe(token, int(sample%2), delta) {
					t.Fatal("UI probe submit")
				}
				for uiProbeFinished() != token {
					if time.Since(at) > time.Second {
						t.Fatal("GUI blocked >1s")
					}
					time.Sleep(time.Millisecond)
				}
				latencies = append(latencies, float64(time.Since(at).Nanoseconds())/1e6)
				time.Sleep(5 * time.Millisecond)
			}
			ordered := append([]float64(nil), latencies...)
			sort.Float64s(ordered)
			data, err := json.Marshal(struct {
				Trial uint64
				RawMS []float64
				P95MS float64
			}{trial + 1, latencies, ordered[94]})
			if err != nil {
				t.Fatal(err)
			}
			t.Log("UI_MEASUREMENT", string(data))
			if ordered[94] > 100 {
				t.Fatal("UI p95 >100ms", ordered[94])
			}
		}
		finished := h.wait("SearchFinished")
		duration := time.Since(started)
		measurement := struct {
			Trial, SetID, Rows, Matches uint64
			Status                      string
			Seconds, MaxGUIGapMS        float64
		}{trial + 1, finished.ResultSetID, finished.SearchRows, finished.SearchMatches, finished.SearchCompleteness, duration.Seconds(), maxGuiGapMS()}
		data, err := json.Marshal(measurement)
		if err != nil {
			t.Fatal(err)
		}
		t.Log("SEARCH_MEASUREMENT", string(data))
		if finished.SearchRows != expected || finished.SearchMatches != expected || finished.SearchCompleteness != "Completed" {
			t.Fatal("incomplete/wrong results", finished)
		}
		if maxGuiGapMS() > 1000 {
			t.Fatal("GUI blocked >1s during search", maxGuiGapMS())
		}
		for deadline := time.Now().Add(4 * time.Second); ; {
			sampleResults()
			time.Sleep(20 * time.Millisecond)
			count, rows, loaded := resultCounts()
			if count == trial+1 && rows >= expected && loaded >= min(expected, 128) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("lazy native preview", count, rows, loaded)
			}
		}
		if trial+1 == sets && os.Getenv("UNIEDIT_SEARCH_NAVIGATE") == "1" {
			started := time.Now()
			for sample := uint64(0); sample < 100; sample++ {
				row := sample * (expected - 1) / 99
				if !resultAction(finished.ResultSetID, row, 0, 3) {
					t.Fatal("result window")
				}
				for deadline := time.Now().Add(10 * time.Second); ; {
					if !sampleResultRow(finished.ResultSetID, row) {
						t.Fatal("result sample")
					}
					time.Sleep(10 * time.Millisecond)
					if resultRowReady() {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("result page absent", row)
					}
				}
				if !resultAction(finished.ResultSetID, row, 0, int(sample%2)) {
					t.Fatal("result activation")
				}
				got := h.wait("ResultNavigated")
				selection := got.View.Selection
				if !selection.Active || selection.Range.Start.PieceID != 1 || selection.Range.Start.Offset != row*1024 || selection.Range.End.Offset != row*1024+5 || got.View.Cursor != selection.Range.End {
					t.Fatal("wrong source line/hit", row, got)
				}
				if (sample+1)%25 == 0 {
					t.Logf("Проверены переходы: %d/100", sample+1)
				}
			}
			t.Logf("NAVIGATION_MEASUREMENT {\"samples\":100,\"correct\":100,\"seconds\":%.9f}", time.Since(started).Seconds())
		}
		if trial+1 == sets && os.Getenv("UNIEDIT_SEARCH_EXPORT") == "1" {
			target := filepath.Join(base, "million-export.txt")
			started := time.Now()
			if !exportResult(finished.ResultSetID, qt.ResultsExportAllAction, 0, 0) {
				t.Fatal("export all")
			}
			for deadline := time.Now().Add(4 * time.Second); ; {
				if !answerDialog(1, target) {
					t.Fatal("export path")
				}
				time.Sleep(20 * time.Millisecond)
				if dialogAnswered() {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("export dialog")
				}
			}
			h.wait("ExportQueued")
			h.wait("ExportFinished")
			seconds := time.Since(started).Seconds()
			file, err := os.Open(target)
			if err != nil {
				t.Fatal(err)
			}
			actual := sha256.New()
			count, err := io.Copy(actual, file)
			closeErr := file.Close()
			if err != nil || closeErr != nil {
				t.Fatal(err, closeErr)
			}
			// Oracle строится из отдельного fixture profile, не из ResultStore.
			label, err := json.Marshal(filepath.Join(corpus, "source.log"))
			if err != nil {
				t.Fatal(err)
			}
			want := sha256.New()
			text := []byte("\tERROR " + strings.Repeat("A", 1017) + "\n")
			for line := uint64(1); line <= expected; line++ {
				_, _ = want.Write(label)
				_, _ = want.Write(strconv.AppendUint([]byte{':'}, line, 10))
				_, _ = want.Write(text)
			}
			if fmt.Sprintf("%x", actual.Sum(nil)) != fmt.Sprintf("%x", want.Sum(nil)) {
				t.Fatal("full export bytes/order mismatch")
			}
			t.Logf("EXPORT_MEASUREMENT {\"rows\":%d,\"bytes\":%d,\"sha256\":\"%x\",\"seconds\":%.9f}", expected, count, actual.Sum(nil), seconds)
		}
	}
	if os.Getenv("UNIEDIT_SEARCH_CANCEL") == "1" {
		if !triggerAction(qt.FindFilesAction) {
			t.Fatal("cancel search start")
		}
		for deadline := time.Now().Add(4 * time.Second); ; {
			if !searchDialog("ERROR", 3, true, false, corpus) {
				t.Fatal("cancel query")
			}
			time.Sleep(20 * time.Millisecond)
			if dialogAnswered() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("cancel query dialog")
			}
		}
		time.Sleep(300 * time.Millisecond)
		started := time.Now()
		if !triggerAction(qt.CancelAction) {
			t.Fatal("cancel action")
		}
		cancelled := h.wait("SearchFinished")
		t.Logf("Cancel worker health: %+v", cancelled.SearchWorkers)
		seconds := time.Since(started).Seconds()
		if cancelled.SearchCompleteness != "Cancelled" || seconds > 1 {
			t.Fatal("cancel not confirmed within 1s", seconds, cancelled)
		}
		t.Logf("CANCEL_MEASUREMENT {\"status\":\"Cancelled\",\"seconds\":%.9f,\"confirmedRows\":%d}", seconds, cancelled.SearchRows)
	}
}
