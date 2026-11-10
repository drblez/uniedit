//go:build integration && linux

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/result"
)

// TestExportJournalKeepsDurableCheckpointAcrossFaults проверяет Write/short write,
// Sync и SyncDirectory: текущий owner отравлен, новый видит только целую точку.
func TestExportJournalKeepsDurableCheckpointAcrossFaults(t *testing.T) {
	for _, fault := range []string{"write", "short", "sync", "directory"} {
		t.Run(fault, func(t *testing.T) {
			store, output, plan, _ := exportFixture(t, false)
			engine, err := result.StartExport(t.Context(), store, output, plan, nil)
			if err != nil {
				t.Fatal(err)
			}
			first, err := result.EncodeExportCheckpoint(engine.Checkpoint())
			if err != nil {
				t.Fatal(err)
			}
			checkpoint := engine.Checkpoint()
			checkpoint.Cursor.Phase = "Prefix"
			second, err := result.EncodeExportCheckpoint(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			_, files := resultFiles(t)
			var directoryErr error
			syncDirectory := func(ctx context.Context) error {
				if directoryErr != nil {
					return directoryErr
				}
				return ctx.Err()
			}
			journal, err := result.OpenExportJournal(t.Context(), files[0], syncDirectory)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = journal.Load(t.Context()); !errors.Is(err, result.ErrExportAbsent) {
				t.Fatal(err)
			}
			if err = journal.Save(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "write":
				files[0].failWrite = exportInjected
			case "short":
				files[0].shortWrite = true
			case "sync":
				files[0].failSync = exportInjected
			case "directory":
				directoryErr = exportInjected
			}
			if err = journal.Save(t.Context(), second); err == nil {
				t.Fatal("fault ignored")
			}
			files[0].failWrite, files[0].failSync = nil, nil
			files[0].shortWrite = false
			directoryErr = nil
			if err = journal.Save(t.Context(), second); !errors.Is(err, result.ErrExportRecovery) {
				t.Fatal("owner reused", err)
			}
			journal, err = result.OpenExportJournal(t.Context(), files[0], syncDirectory)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := journal.Load(t.Context())
			if err != nil || !bytes.Equal(loaded, first) && !bytes.Equal(loaded, second) {
				t.Fatal("torn checkpoint", err)
			}
			if err = journal.Save(t.Context(), second); err != nil {
				t.Fatal(err)
			}
			loaded, err = journal.Load(t.Context())
			if err != nil || !bytes.Equal(loaded, second) {
				t.Fatal(err)
			}
			if files[0].maxTransfer > 64<<10 {
				t.Fatal("oversized transfer", files[0].maxTransfer)
			}
		})
	}
}

// TestExportJournalLargeMetadataTornSlotAndUnknownSchema проверяет checkpoint
// больше кадра 64 КиБ, физически обрезанный новый слот и сохранение неизвестной схемы.
func TestExportJournalLargeMetadataTornSlotAndUnknownSchema(t *testing.T) {
	store, output, plan, _ := exportFixture(t, false)
	engine, err := result.StartExport(t.Context(), store, output, plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := result.EncodeExportCheckpoint(engine.Checkpoint())
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := engine.Checkpoint()
	checkpoint.Plan.Destination = "/" + strings.Repeat("\u2028", 19000)
	second, err := result.EncodeExportCheckpoint(checkpoint)
	if err != nil || len(second) <= 64<<10 {
		t.Fatal(len(second), err)
	}
	_, files := resultFiles(t)
	journal, err := result.OpenExportJournal(t.Context(), files[0], func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.Save(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err = journal.Save(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	if files[0].maxTransfer > 64<<10 {
		t.Fatal(files[0].maxTransfer)
	}
	if err = files[0].file.Truncate((512 << 10) + 31); err != nil {
		t.Fatal(err)
	}
	journal, err = result.OpenExportJournal(t.Context(), files[0], func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := journal.Load(t.Context())
	if err != nil || !bytes.Equal(loaded, first) {
		t.Fatal("old slot lost", err)
	}
	if _, err = files[0].file.WriteAt([]byte("UEJ9"), 512<<10); err != nil {
		t.Fatal(err)
	}
	if _, err = result.OpenExportJournal(t.Context(), files[0], func(ctx context.Context) error { return ctx.Err() }); !errors.Is(err, result.ErrExportSchema) {
		t.Fatal("unknown overwritten", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = journal.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Повреждённый UEX1 не получает новую внешнюю валидную подпись.
	if err = journal.Save(t.Context(), []byte("invalid")); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal(err)
	}
}
