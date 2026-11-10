//go:build integration

package integration_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// TestResultLedgerResumePreservesSourceIDsAndSkips проверяет независимые data/index
// Sync, скрытый unconfirmed source и повтор после проверки владельца/pins.
func TestResultLedgerResumePreservesSourceIDsAndSkips(t *testing.T) {
	for _, step := range []string{"data-write", "data-sync", "index-write", "index-sync"} {
		t.Run(step, func(t *testing.T) {
			_, files := resultFiles(t)
			ledger, err := result.CreateLedger(t.Context(), files[0], files[2], resultIdentity())
			if err != nil {
				t.Fatal(err)
			}
			entry := result.LedgerEntry{Source: &result.SourceRecord{ID: 1, Target: search.SearchTarget{Version: search.SearchVersion{DocumentID: 1, RootID: 1, Revision: 1}}, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}}}
			if err = ledger.Append(t.Context(), entry); err != nil {
				t.Fatal(err)
			}
			skip := result.LedgerEntry{Skipped: &search.SkippedFile{Path: filepath.Join(t.TempDir(), "недоступный.log"), Reason: "AccessFailed"}}
			if err = ledger.Append(t.Context(), skip); err != nil {
				t.Fatal(err)
			}
			boundary := ledger.Boundary()
			fault := errors.New("управляемый отказ ledger")
			switch step {
			case "data-write":
				files[0].failWrite = fault
			case "data-sync":
				files[0].failSync = fault
			case "index-write":
				files[2].failWrite = fault
			case "index-sync":
				files[2].failSync = fault
			}
			entry.Source.ID = 2
			if err = ledger.Append(t.Context(), entry); !errors.Is(err, fault) || ledger.Boundary() != boundary {
				t.Fatal(ledger.Boundary(), err)
			}
			if err = ledger.Append(t.Context(), entry); !errors.Is(err, result.ErrFailed) {
				t.Fatal("слепой повтор допущен", err)
			}
			for _, file := range files {
				file.failWrite, file.failSync = nil, nil
			}
			view, err := result.OpenLedgerAt(t.Context(), files[0], files[2], resultIdentity(), boundary)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = view.ReadSource(t.Context(), 2); !errors.Is(err, result.ErrInvalid) {
				t.Fatal(err)
			}
			if _, err = result.ResumeLedger(t.Context(), files[0], files[2], resultIdentity(), boundary, func(context.Context) error { return fault }); !errors.Is(err, fault) {
				t.Fatal(err)
			}
			ledger, err = result.ResumeLedger(t.Context(), files[0], files[2], resultIdentity(), boundary, func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			if err = ledger.Append(t.Context(), entry); err != nil {
				t.Fatal(err)
			}
			if source, err := ledger.ReadSource(t.Context(), 2); err != nil || source.ID != 2 {
				t.Fatal(source, err)
			}
			seen := 0
			end, err := ledger.ReadEntries(t.Context(), 64, 256, func(e result.LedgerEntry) error {
				if seen == 1 && (e.Skipped == nil || e.Skipped.Path != skip.Skipped.Path) {
					t.Fatal(e)
				}
				seen++
				return nil
			})
			if err != nil || seen != 3 || end != ledger.Boundary().Bytes || ledger.Boundary().Sources != 2 || ledger.Boundary().Skips != 1 {
				t.Fatal(end, seen, err)
			}
		})
	}
}
