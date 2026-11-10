//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestSearchScopeResumeAfterConfirmedWorkerExit проверяет общий restart после
// физического выхода Bulk, включая file prefix, directory cursor, ledger и store.
func TestSearchScopeResumeAfterConfirmedWorkerExit(t *testing.T) {
	f := newRemoteMatchFixture(t)
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "input.log"), []byte(strings.Repeat("ERROR\n", 260)), 0600); err != nil {
		t.Fatal(err)
	}
	request := search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: search.DirectoryScope, Directory: base}
	query, err := search.QueryHash(request, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		t.Fatal(err)
	}
	identity := result.Identity{SetID: 1, Generation: 1, QuerySHA256: query}
	openFiles := func(mode platform.OpenMode) ([7]*worker.RemoteFile, *worker.RemoteDirectory) {
		dir, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
		if err != nil {
			t.Fatal(err)
		}
		var files [7]*worker.RemoteFile
		for i := range files {
			files[i], err = dir.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 3), Generation: 1}, mode)
			if err != nil {
				t.Fatal(err)
			}
		}
		return files, dir
	}
	files, dir := openFiles(platform.CreateNew)
	backends := func() result.Backends { return result.Backends{Metadata: files[0], Payload: files[1], Index: files[2]} }
	store, err := result.Create(f.ctx, backends(), identity)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := app.OpenSearchRunJournal(f.ctx, files[3])
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := result.CreateLedger(f.ctx, files[4], files[5], identity)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := search.CreatePathQueue(f.ctx, files[6], query)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(ctx context.Context, bytes uint64) (func(), error) {
		if bytes > 128<<20 {
			return nil, search.ErrResource
		}
		return func() {}, ctx.Err()
	}
	scanner, err := app.NewSearchScanner(f.ctx, request, nil, nil, admit)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.Close()
	if err = dir.SyncCache(f.ctx); err != nil {
		t.Fatal(err)
	}
	oldGeneration := uint64(1) // NewPool начинает каждую физическую роль с поколения 1.
	stopped := false
	crash := errors.New("подтверждённый выход владельца после durable manifest")
	opener := func(ctx context.Context, target search.SearchTarget, id uint64) (*app.SearchInput, error) {
		return app.OpenSearchFile(ctx, f.pool, target, document.RootID(id), nil, nil)
	}
	runner := app.SearchScopeRunner{Request: request, Store: store, Ledger: ledger, Journal: journal, Scanner: scanner, Walker: &worker.DirectoryWalker{Pool: f.pool, Queue: queue}, Open: opener, Published: func(state app.SearchRunState) error {
		if state.Boundary.Rows != 128 {
			return nil
		}
		if err := f.pool.StopWorker(1, oldGeneration); err != nil {
			return err
		}
		if err := f.pool.WaitWorker(f.ctx, 1, oldGeneration); err != nil {
			return err
		}
		stopped = true
		return crash
	}}
	report, err := runner.Run(f.ctx)
	if !errors.Is(err, crash) || !stopped || report.Completeness == result.Completed || report.State.Boundary.Rows != 128 || report.State.Directory == nil {
		t.Fatal(report, stopped, err)
	}
	state := report.State
	old := f.pool.Snapshots()[0]
	if old.Alive || !old.WaitConfirmed {
		t.Fatal(old)
	}
	if err = f.pool.ConfirmInspection(1, oldGeneration); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.RestartSlot(1, oldGeneration, os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy()); err != nil {
		t.Fatal(err)
	}
	files, _ = openFiles(platform.ReadWrite)
	authorize := func(context.Context) error {
		if !stopped || old.Alive || !old.WaitConfirmed || f.pool.Snapshots()[0].PID == old.PID {
			t.Fatal("прежний owner не завершён")
		}
		return nil // Экспортных pins в этом изолированном тесте нет.
	}
	if _, err := f.line.Size(f.ctx); !errors.Is(err, platform.ErrClosed) {
		t.Fatal("старый handle допущен после RestartSlot", err)
	}
	store, err = result.Resume(f.ctx, backends(), identity, state.Boundary.IndexBytes, state.Boundary.Rows, func(ctx context.Context, id result.Identity, b result.Boundary) error { return authorize(ctx) })
	if err != nil {
		t.Fatal(err)
	}
	ledger, err = result.ResumeLedger(f.ctx, files[4], files[5], identity, state.Ledger, authorize)
	if err != nil {
		t.Fatal(err)
	}
	journal, err = app.OpenSearchRunJournal(f.ctx, files[3])
	if err != nil {
		t.Fatal(err)
	}
	queue, err = search.OpenPathQueue(f.ctx, files[6], query, state.Directory.Queue)
	if err != nil {
		t.Fatal(err)
	}
	runner = app.SearchScopeRunner{Request: request, Store: store, Ledger: ledger, Journal: journal, Scanner: scanner, Walker: &worker.DirectoryWalker{Pool: f.pool, Queue: queue, Resume: state.Directory}, Open: opener, Resume: &state}
	report, err = runner.Run(f.ctx)
	if err != nil || report.Completeness != result.Completed || report.State.Boundary.Rows != 260 || report.State.Boundary.Matches != 260 || report.State.Ledger.Sources != 1 {
		t.Fatal(report, err)
	}
	rows, err := store.ReadPage(f.ctx, 0, 256)
	if err != nil || len(rows) != 256 {
		t.Fatal(len(rows), err)
	}
	for i, row := range rows {
		if row.SourceLine != uint64(i+1) {
			t.Fatal(i, row.SourceLine)
		}
	}
	rows, err = store.ReadPage(f.ctx, 256, 256)
	if err != nil || len(rows) != 4 || rows[3].SourceLine != 260 {
		t.Fatal(rows, err)
	}
}
