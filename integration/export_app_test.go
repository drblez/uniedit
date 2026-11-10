//go:build integration && linux

package integration_test

import (
	"bytes"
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

// TestProductionExportAdapterRestoresAfterClosingOwners проходит реальный
// app adapter/четыре worker: protected registry/definition/selection/journal,
// отмена с durable prefix, закрытие всех owners и resume без source document.
func TestProductionExportAdapterRestoresAfterClosingOwners(t *testing.T) {
	for _, selected := range []bool{false, true} {
		t.Run(map[bool]string{false: "all", true: "selected"}[selected], func(t *testing.T) {
			f := newRemoteMatchFixture(t)
			if err := f.line.Close(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.pattern.Close(f.ctx); err != nil {
				t.Fatal(err)
			}
			base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "export-app-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(base)
			directory, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 77}})
			if err != nil {
				t.Fatal(err)
			}
			defer directory.Close(f.ctx)
			create := func(name platform.ObjectName) *worker.Object {
				t.Helper()
				file, err := directory.OpenObject(f.ctx, name, platform.CreateNew)
				if err != nil {
					t.Fatal(err)
				}
				if err = file.Sync(f.ctx); err != nil {
					t.Fatal(err)
				}
				if err = file.Close(f.ctx); err != nil {
					t.Fatal(err)
				}
				if err = directory.SyncCache(f.ctx); err != nil {
					t.Fatal(err)
				}
				object, err := directory.Object(name, true)
				if err != nil {
					t.Fatal(err)
				}
				return object
			}
			identity := resultIdentity()
			identity.Generation = 77
			var storeFiles [3]document.PageBackend
			for index := range storeFiles {
				storeFiles[index] = create(platform.ObjectName{Kind: platform.CacheObject, ID: uint64(index + 1), Generation: 77})
			}
			store, err := result.Create(f.ctx, result.Backends{Metadata: storeFiles[0], Payload: storeFiles[1], Index: storeFiles[2]}, identity)
			if err != nil {
				t.Fatal(err)
			}
			texts := []string{strings.Repeat("я", 600000) + "END", "пропустить", "last ERROR"}
			var rows []result.ResultRow
			for index, text := range texts {
				rows = append(rows, resultRowContext(t, f.ctx, store, text, uint64(index+10)))
			}
			if err = store.CommitBatch(f.ctx, rows); err != nil {
				t.Fatal(err)
			}
			ledgerFiles := [2]document.PageBackend{create(platform.ObjectName{Kind: platform.CacheObject, ID: 4, Generation: 77}), create(platform.ObjectName{Kind: platform.CacheObject, ID: 5, Generation: 77})}
			ledger, err := result.CreateLedger(f.ctx, ledgerFiles[0], ledgerFiles[1], identity)
			if err != nil {
				t.Fatal(err)
			}
			label := `C:\данные\исходный.log`
			for id := uint64(1); id <= 3; id++ {
				if err = ledger.Append(f.ctx, result.LedgerEntry{Source: &result.SourceRecord{ID: id, Target: search.SearchTarget{Version: rows[0].Version}, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, DisplayName: label}}); err != nil {
					t.Fatal(err)
				}
			}
			registryFile := create(platform.ObjectName{Kind: platform.ExportObject, ID: 1, Generation: 1})
			registry, err := result.OpenExportRegistry(f.ctx, registryFile, directory.SyncCache)
			if err != nil {
				t.Fatal(err)
			}
			pin, err := registry.Reserve(f.ctx, identity)
			if err != nil {
				t.Fatal(err)
			}
			selection := result.ExportSelection{All: true, Rows: 3, SHA256: result.AllSelectionHash(3)}
			var selectionReader *result.ExportSelectionReader
			if selected {
				selectionFile := create(platform.ObjectName{Kind: platform.ExportObject, ID: pin.ID, Generation: 2})
				selection, err = result.CreateExportSelection(f.ctx, selectionFile, pin.ID, 2, identity, 3, func(emit func(uint64) error) error {
					if err := emit(0); err != nil {
						return err
					}
					return emit(2)
				})
				if err != nil {
					t.Fatal(err)
				}
				selectionReader, err = result.OpenExportSelection(f.ctx, selectionFile, selection, identity, 3)
				if err != nil {
					t.Fatal(err)
				}
			}
			plan := result.ExportPlan{ExportID: pin.ID, Store: identity, Boundary: store.Boundary(), SourceLedger: ledger.Boundary(), Completeness: result.Incomplete, Selection: selection, Format: "file-text-v1", Encoding: document.UTF8, Destination: filepath.Join(base, "output.txt")}
			definition := create(platform.ObjectName{Kind: platform.ExportObject, ID: pin.ID, Generation: 1})
			encoded, err := result.EncodeExportPlan(plan)
			if err != nil {
				t.Fatal(err)
			}
			for offset := 0; offset < len(encoded); {
				end := min(len(encoded), offset+(64<<10))
				if _, err = definition.WriteAt(f.ctx, encoded[offset:end], int64(offset)); err != nil {
					t.Fatal(err)
				}
				offset = end
			}
			if err = definition.Sync(f.ctx); err != nil {
				t.Fatal(err)
			}
			journalFile := create(platform.ObjectName{Kind: platform.ExportObject, ID: pin.ID, Generation: 3})
			journal, err := result.OpenExportJournal(f.ctx, journalFile, directory.SyncCache)
			if err != nil {
				t.Fatal(err)
			}
			target, err := f.pool.OpenExportTarget(f.ctx, plan.Destination, pin.ID, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			files, err := app.NewResultExportFiles(f.ctx, app.ResultExportConfig{Plan: plan, Registry: registry, Definition: definition, Journal: journal, Target: target, Store: store, Ledger: ledger, Selection: selectionReader})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			ticks := 0
			now := func() time.Time {
				ticks++
				if ticks == 8 {
					cancel()
				}
				return time.Unix(100+int64(ticks*2), 0)
			}
			engine, err := result.StartExport(f.ctx, store, files, plan, now)
			if err != nil {
				t.Fatal(err)
			}
			if err = files.ReleasePins(f.ctx, plan); !errors.Is(err, result.ErrExportRecovery) {
				t.Fatal("unrequested discard accepted", err)
			}
			if err = engine.Run(ctx, nil); !errors.Is(err, context.Canceled) {
				t.Fatal("not cancelled", err)
			}
			point := engine.Checkpoint()
			if point.ConfirmedOutputBytes == 0 || point.Cursor.Phase == "Done" {
				t.Fatal("no partial checkpoint", point.Cursor)
			}
			if _, err = os.Stat(plan.Destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("partial published", err)
			}
			cleanup, stop := context.WithTimeout(worker.WithOperationID(context.Background(), 1), 2*time.Second)
			defer stop()
			if err = target.Close(cleanup); err != nil {
				t.Fatal(err)
			}
			if err = directory.Close(cleanup); err != nil {
				t.Fatal(err)
			}
			// Все transient Go owners заменены: retained definition/payload только на диске.
			directory, err = f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 77}})
			if err != nil {
				t.Fatal(err)
			}
			defer directory.Close(f.ctx)
			object := func(kind platform.ObjectKind, id, generation uint64, writable bool) *worker.Object {
				t.Helper()
				object, err := directory.Object(platform.ObjectName{Kind: kind, ID: id, Generation: generation}, writable)
				if err != nil {
					t.Fatal(err)
				}
				return object
			}
			registry, err = result.OpenExportRegistry(f.ctx, object(platform.ExportObject, 1, 1, true), directory.SyncCache)
			if err != nil {
				t.Fatal(err)
			}
			definition = object(platform.ExportObject, pin.ID, 1, false)
			journal, err = result.OpenExportJournal(f.ctx, object(platform.ExportObject, pin.ID, 3, true), directory.SyncCache)
			if err != nil {
				t.Fatal(err)
			}
			store, err = result.OpenAtBoundary(f.ctx, result.Backends{Metadata: object(platform.CacheObject, 1, 77, false), Payload: object(platform.CacheObject, 2, 77, false), Index: object(platform.CacheObject, 3, 77, false)}, identity, plan.Boundary.IndexBytes, plan.Boundary.Rows)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err = result.OpenLedgerAt(f.ctx, object(platform.CacheObject, 4, 77, false), object(platform.CacheObject, 5, 77, false), identity, plan.SourceLedger)
			if err != nil {
				t.Fatal(err)
			}
			if selected {
				selectionReader, err = result.OpenExportSelection(f.ctx, object(platform.ExportObject, pin.ID, 2, false), plan.Selection, identity, 3)
				if err != nil {
					t.Fatal(err)
				}
			}
			evidence := platform.ExportTargetEvidence{Directory: point.Directory, TransactionDirectory: point.TransactionDirectory, Temp: point.Temp, Bytes: point.ConfirmedOutputBytes, SHA256: point.PrefixSHA256}
			target, err = f.pool.OpenExportTarget(f.ctx, plan.Destination, pin.ID, &evidence, false)
			if target != nil {
				defer target.Close(f.ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			files, err = app.NewResultExportFiles(f.ctx, app.ResultExportConfig{Plan: plan, Registry: registry, Definition: definition, Journal: journal, Target: target, Store: store, Ledger: ledger, Selection: selectionReader})
			if err != nil {
				t.Fatal(err)
			}
			engine, err = result.ResumeExport(f.ctx, store, files, plan, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = engine.Run(f.ctx, nil); err != nil {
				t.Fatal(err)
			}
			entry, err := registry.Entry(f.ctx, pin.ID)
			if err != nil || !entry.Released {
				t.Fatal("pin retained", entry, err)
			}
			var expected bytes.Buffer
			expected.WriteString("# Неполный набор результатов\n")
			for index, text := range texts {
				if selected && index == 1 {
					continue
				}
				expected.WriteString(strconv.Quote(label) + ":" + strconv.Itoa(index+10) + "\t" + text + "\n")
			}
			actual, err := os.ReadFile(plan.Destination)
			if err != nil || !bytes.Equal(actual, expected.Bytes()) {
				t.Fatal("different output", len(actual), expected.Len(), err)
			}
		})
	}
}
