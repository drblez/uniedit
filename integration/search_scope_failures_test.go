//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// realScopeFixture связывает production runner с девятью реальными cache files.
type realScopeFixture struct {
	remote remoteMatchFixture
	runner app.SearchScopeRunner
}

// newRealScopeFixture создаёт один изолированный набор; cleanup pool подтверждает Wait.
func newRealScopeFixture(t *testing.T, request search.SearchRequest) *realScopeFixture {
	t.Helper()
	f := newRemoteMatchFixture(t)
	query, err := search.QueryHash(request, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		t.Fatal(err)
	}
	identity := result.Identity{SetID: request.ID, Generation: 1, QuerySHA256: query}
	dir, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	open := func(id uint64) *worker.RemoteFile {
		file, err := dir.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: id, Generation: 1}, platform.CreateNew)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	store, err := result.Create(f.ctx, result.Backends{Metadata: open(3), Payload: open(4), Index: open(5)}, identity)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := app.OpenSearchRunJournal(f.ctx, open(6))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := result.CreateLedger(f.ctx, open(7), open(8), identity)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := search.CreatePathQueue(f.ctx, open(9), query)
	if err != nil {
		t.Fatal(err)
	}
	scanner, err := app.NewSearchScanner(f.ctx, request, f.line, f.pattern, func(ctx context.Context, bytes uint64) (func(), error) {
		if bytes > 128<<20 {
			return nil, search.ErrResource
		}
		return func() {}, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scanner.Close)
	if err = dir.SyncCache(f.ctx); err != nil {
		t.Fatal(err)
	}
	runner := app.SearchScopeRunner{Request: request, Store: store, Ledger: ledger, Journal: journal, Scanner: scanner, Walker: &worker.DirectoryWalker{Pool: f.pool, Queue: queue}, Open: func(ctx context.Context, target search.SearchTarget, id uint64) (*app.SearchInput, error) {
		return app.OpenSearchFile(ctx, f.pool, target, document.RootID(id), nil, f.line)
	}}
	return &realScopeFixture{remote: f, runner: runner}
}

// TestSearchScopeInvalidEncodingKeepsConfirmedPrefixAndContinues проверяет отказ
// до первой строки и после нескольких Commit: draft отбрасывается, другой файл
// обрабатывается, а старые подтверждённые строки остаются доступны.
func TestSearchScopeInvalidEncodingKeepsConfirmedPrefixAndContinues(t *testing.T) {
	for _, goodLines := range []int{0, 2000} {
		name := "before-first-line"
		if goodLines > 0 {
			name = "after-commits"
		}
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			bad := append([]byte(strings.Repeat("ERROR\n", goodLines)+strings.Repeat("x", 100000)), 0xff)
			if err := os.WriteFile(filepath.Join(base, "bad.log"), bad, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "good.log"), []byte("ERROR\nERROR\n"), 0600); err != nil {
				t.Fatal(err)
			}
			f := newRealScopeFixture(t, search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: search.DirectoryScope, Directory: base})
			f.runner.Now = func() time.Time { return time.Unix(1, 0) }
			report, err := f.runner.Run(f.remote.ctx)
			want := uint64(goodLines/128*128 + 2)
			if err != nil || report.Completeness != result.Incomplete || report.State.Boundary.Rows != want || report.State.Ledger.Sources != 2 || report.State.Ledger.Skips != 1 {
				t.Fatal(report, err)
			}
			seen := uint64(0)
			for first := uint64(0); first < want; {
				rows, err := f.runner.Store.ReadPage(f.remote.ctx, first, 256)
				if err != nil || len(rows) == 0 {
					t.Fatal(first, err)
				}
				for _, row := range rows {
					record, err := f.runner.Ledger.ReadSource(f.remote.ctx, row.SourceID)
					if err != nil {
						t.Fatal(err)
					}
					if filepath.Base(record.Target.Path) == "bad.log" && row.SourceLine > uint64(goodLines/128*128) {
						t.Fatal("draft стал результатом", row.SourceLine)
					}
					seen++
				}
				first += uint64(len(rows))
			}
			if seen != want {
				t.Fatal(seen, want)
			}
		})
	}
}

// TestGroupedSearchInvalidEncodingDiscardsOnlyDraftMetadata проходит production
// group path: повреждение после durable 8-МиБ prefix удаляет только его draft,
// второй файл не получает старую metadata из кэша, Completed не объявляется.
func TestGroupedSearchInvalidEncodingDiscardsOnlyDraftMetadata(t *testing.T) {
	for _, goodLines := range []int{2000, 8300} {
		t.Run(strconv.Itoa(goodLines), func(t *testing.T) {
			base := t.TempDir()
			line := "ERROR" + strings.Repeat("x", 1018) + "\n"
			bad := append([]byte(strings.Repeat(line, goodLines)+"tail"), 0xff)
			if err := os.WriteFile(filepath.Join(base, "a-bad.log"), bad, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "b-good.log"), []byte("ERROR valid\nERROR valid\n"), 0600); err != nil {
				t.Fatal(err)
			}
			f := newRealScopeFixture(t, search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: search.DirectoryScope, Directory: base})
			f.runner.GroupCommits = true
			f.runner.Now = func() time.Time { return time.Unix(1, 0) }
			report, err := f.runner.Run(f.remote.ctx)
			confirmed := uint64(goodLines / 8192 * 8192)
			if err != nil || report.Completeness != result.Incomplete || report.State.Ledger.Skips != 1 || report.State.Boundary.Rows != confirmed+2 {
				t.Fatal(report, err)
			}
			good, badRows := uint64(0), uint64(0)
			for first := uint64(0); first < confirmed+2; {
				rows, err := f.runner.Store.ReadPage(f.remote.ctx, first, 256)
				if err != nil || len(rows) == 0 {
					t.Fatal(first, err)
				}
				for _, row := range rows {
					record, err := f.runner.Ledger.ReadSource(f.remote.ctx, row.SourceID)
					if err != nil {
						t.Fatal(err)
					}
					if filepath.Base(record.Target.Path) == "a-bad.log" {
						badRows++
						if row.SourceLine > confirmed {
							t.Fatal("draft published", row.SourceLine)
						}
						continue
					}
					good++
					if row.SourceLine != good {
						t.Fatal("source line", row.SourceLine, good)
					}
					var got strings.Builder
					if err = f.runner.Store.ReadPayload(f.remote.ctx, row.PayloadRef, 0, row.PayloadRef.Length, func(data []byte) error { _, err := got.Write(data); return err }); err != nil || got.String() != "ERROR valid" {
						t.Fatal(got.String(), err)
					}
				}
				first += uint64(len(rows))
			}
			if good != 2 || badRows != confirmed {
				t.Fatal(good, badRows, confirmed)
			}
		})
	}
}

// TestSearchScopeRegexpCancelStopsWithinOneSecond измеряет весь app запуск:
// Cancel непрерываемого FindAll, Wait владельца, Close source/directory и исход.
func TestSearchScopeRegexpCancelStopsWithinOneSecond(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "input.log"), []byte(strings.Repeat("A", 32768)), 0600); err != nil {
		t.Fatal(err)
	}
	f := newRealScopeFixture(t, search.SearchRequest{ID: 1, Pattern: `.*[^A-Z]|[A-Z]`, Regexp: true, CaseSensitive: true, Scope: search.DirectoryScope, Directory: base, RegexpCallBudget: time.Minute})
	ctx, cancel := context.WithCancel(f.remote.ctx)
	defer cancel()
	type outcome struct {
		report app.SearchScopeReport
		err    error
	}
	done := make(chan outcome, 1)
	go func() { report, err := f.runner.Run(ctx); done <- outcome{report, err} }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		state := f.remote.pool.Snapshots()[0]
		if state.IO.Active && state.IO.Kind == "Regexp" && state.IO.StepID >= 6 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("FindAll не начался", state)
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	cancel()
	stoppedResult := <-done
	elapsed := time.Since(start)
	state := f.remote.pool.Snapshots()[0]
	if stoppedResult.err == nil || !errors.Is(stoppedResult.err, context.Canceled) || stoppedResult.report.Completeness == result.Completed || stoppedResult.report.State.Boundary.Rows != 0 || !state.WaitConfirmed || elapsed > time.Second {
		t.Fatal(stoppedResult, state, elapsed)
	}
	t.Logf("SEARCH_SCOPE_CANCEL stopped_ms=%.3f wait_confirmed=%t rows=%d", float64(elapsed)/float64(time.Millisecond), state.WaitConfirmed, stoppedResult.report.State.Boundary.Rows)
}
