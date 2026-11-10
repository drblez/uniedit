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

// failReadAtEnd внедряет отказ чтения IOFailure в файл с именем name: порция,
// дошедшая до конца файла, отвергается до разбора её строк. Недопустимые байты
// больше не прерывают поиск, поэтому отказ посреди файла моделируется так.
func (f *realScopeFixture) failReadAtEnd(name string) {
	open := f.runner.Open
	f.runner.Open = func(ctx context.Context, target search.SearchTarget, id uint64) (*app.SearchInput, error) {
		input, err := open(ctx, target, id)
		if err != nil || filepath.Base(target.Path) != name {
			return input, err
		}
		scan, size := input.Input.Scan, input.Input.Bytes
		input.Input.Scan = func(ctx context.Context, checkpoint *search.Checkpoint, observer func(uint64, []byte) error, emit func(search.PreparedLine) error) error {
			return scan(ctx, checkpoint, func(offset uint64, data []byte) error {
				if offset+uint64(len(data)) == size {
					return &worker.RemoteError{Code: "IOFailure"}
				}
				// Scan допускает nil observer (search/job_input.go).
				if observer == nil {
					return nil
				}
				return observer(offset, data)
			}, emit)
		}
		return input, nil
	}
}

// newErrorScopeFixture записывает files во временный каталог и готовит поиск
// ERROR с учётом регистра по этому каталогу с постоянным временем Now.
func newErrorScopeFixture(t *testing.T, files map[string][]byte) *realScopeFixture {
	t.Helper()
	base := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(base, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	f := newRealScopeFixture(t, search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: search.DirectoryScope, Directory: base})
	f.runner.Now = func() time.Time { return time.Unix(1, 0) }
	return f
}

// forEachRow обходит первые count подтверждённых строк результата страницами по
// 256 и передаёт visit каждую строку с именем её исходного файла.
func (f *realScopeFixture) forEachRow(t *testing.T, count uint64, visit func(row result.ResultRow, name string)) {
	t.Helper()
	for first := uint64(0); first < count; {
		rows, err := f.runner.Store.ReadPage(f.remote.ctx, first, 256)
		if err != nil || len(rows) == 0 {
			t.Fatal(first, err)
		}
		for _, row := range rows {
			record, err := f.runner.Ledger.ReadSource(f.remote.ctx, row.SourceID)
			if err != nil {
				t.Fatal(err)
			}
			visit(row, filepath.Base(record.Target.Path))
		}
		first += uint64(len(rows))
	}
}

// rowPayload читает payload строки результата целиком.
func (f *realScopeFixture) rowPayload(row result.ResultRow) (string, error) {
	var got strings.Builder
	err := f.runner.Store.ReadPayload(f.remote.ctx, row.PayloadRef, 0, row.PayloadRef.Length, func(data []byte) error { _, err := got.Write(data); return err })
	return got.String(), err
}

// TestSearchScopeReadFailureKeepsConfirmedPrefixAndContinues проверяет отказ
// до первой строки и после нескольких Commit: draft отбрасывается, другой файл
// обрабатывается, а старые подтверждённые строки остаются доступны.
func TestSearchScopeReadFailureKeepsConfirmedPrefixAndContinues(t *testing.T) {
	for _, goodLines := range []int{0, 2000} {
		name := "before-first-line"
		if goodLines > 0 {
			name = "after-commits"
		}
		t.Run(name, func(t *testing.T) {
			f := newErrorScopeFixture(t, map[string][]byte{
				"bad.log":  []byte(strings.Repeat("ERROR\n", goodLines) + strings.Repeat("x", 100000)),
				"good.log": []byte("ERROR\nERROR\n"),
			})
			f.failReadAtEnd("bad.log")
			report, err := f.runner.Run(f.remote.ctx)
			want := uint64(goodLines/128*128 + 2)
			if err != nil || report.Completeness != result.Incomplete || report.State.Boundary.Rows != want || report.State.Ledger.Sources != 2 || report.State.Ledger.Skips != 1 {
				t.Fatal(report, err)
			}
			seen := uint64(0)
			f.forEachRow(t, want, func(row result.ResultRow, name string) {
				if name == "bad.log" && row.SourceLine > uint64(goodLines/128*128) {
					t.Fatal("draft стал результатом", row.SourceLine)
				}
				seen++
			})
			if seen != want {
				t.Fatal(seen, want)
			}
		})
	}
}

// TestGroupedSearchReadFailureDiscardsOnlyDraftMetadata проходит production
// group path: отказ чтения после durable 8-МиБ prefix удаляет только его draft,
// второй файл не получает старую metadata из кэша, Completed не объявляется.
func TestGroupedSearchReadFailureDiscardsOnlyDraftMetadata(t *testing.T) {
	for _, goodLines := range []int{2000, 8300} {
		t.Run(strconv.Itoa(goodLines), func(t *testing.T) {
			line := "ERROR" + strings.Repeat("x", 1018) + "\n"
			f := newErrorScopeFixture(t, map[string][]byte{
				"a-bad.log":  []byte(strings.Repeat(line, goodLines) + "tail"),
				"b-good.log": []byte("ERROR valid\nERROR valid\n"),
			})
			f.failReadAtEnd("a-bad.log")
			f.runner.GroupCommits = true
			report, err := f.runner.Run(f.remote.ctx)
			confirmed := uint64(goodLines / 8192 * 8192)
			if err != nil || report.Completeness != result.Incomplete || report.State.Ledger.Skips != 1 || report.State.Boundary.Rows != confirmed+2 {
				t.Fatal(report, err)
			}
			good, badRows := uint64(0), uint64(0)
			f.forEachRow(t, confirmed+2, func(row result.ResultRow, name string) {
				if name == "a-bad.log" {
					badRows++
					if row.SourceLine > confirmed {
						t.Fatal("draft published", row.SourceLine)
					}
					return
				}
				good++
				if row.SourceLine != good {
					t.Fatal("source line", row.SourceLine, good)
				}
				if got, err := f.rowPayload(row); err != nil || got != "ERROR valid" {
					t.Fatal(got, err)
				}
			})
			if good != 2 || badRows != confirmed {
				t.Fatal(good, badRows, confirmed)
			}
		})
	}
}

// TestSearchScopeSearchesFilesWithInvalidBytes ищет в файлах с недопустимыми
// байтами, в том числе в конце файла после нескольких Commit: файлы не
// пропускаются, payload строк сохраняет байты проекции, поиск завершён полностью.
func TestSearchScopeSearchesFilesWithInvalidBytes(t *testing.T) {
	for _, group := range []bool{false, true} {
		t.Run("group-"+strconv.FormatBool(group), func(t *testing.T) {
			const goodLines = 2000
			f := newErrorScopeFixture(t, map[string][]byte{
				"bad.log":    append([]byte(strings.Repeat("ERROR\n", goodLines)+strings.Repeat("x", 100000)), 0xff),
				"good.log":   []byte("ERROR\nERROR\n"),
				"binary.bin": []byte("\x00\xffERROR\xe2\x82\n\x80\x80ERROR"),
			})
			f.runner.GroupCommits = group
			report, err := f.runner.Run(f.remote.ctx)
			want := uint64(goodLines + 4)
			if err != nil || report.Completeness != result.Completed || report.State.Boundary.Rows != want || report.State.Ledger.Sources != 3 || report.State.Ledger.Skips != 0 {
				t.Fatal(report, err)
			}
			binaryRows := map[uint64]string{}
			f.forEachRow(t, want, func(row result.ResultRow, name string) {
				if name != "binary.bin" {
					return
				}
				got, err := f.rowPayload(row)
				if err != nil {
					t.Fatal(err)
				}
				binaryRows[row.SourceLine] = got
			})
			if len(binaryRows) != 2 || binaryRows[1] != "\x00\xffERROR\xe2\x82" || binaryRows[2] != "\x80\x80ERROR" {
				t.Fatalf("%x %x %d", binaryRows[1], binaryRows[2], len(binaryRows))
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
