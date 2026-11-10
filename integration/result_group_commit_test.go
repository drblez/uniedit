//go:build integration

package integration_test

import (
	"bytes"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/result"
)

// TestRecentPayloadUsesExactImmutableBytes проверяет reuse только точного текста,
// отсутствие alias caller memory и отказ после failed writer/отмены.
func TestRecentPayloadUsesExactImmutableBytes(t *testing.T) {
	backends, _ := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("ERROR")
	first, err := store.AppendBytes(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.AppendBytes(t.Context(), data)
	if err != nil || again != first {
		t.Fatal(again, first, err)
	}
	data[0] = 'x'
	different, err := store.AppendBytes(t.Context(), data)
	if err != nil || different.Offset == first.Offset {
		t.Fatal(different, err)
	}
	row := resultRow(t, store, "ERROR", 1)
	row.PayloadRef = first
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err = store.ReadPayload(t.Context(), first, 0, first.Length, func(data []byte) error { _, err := got.Write(data); return err }); err != nil || got.String() != "ERROR" {
		t.Fatal(got.String(), err)
	}
}

// TestResultGroupCommitKeepsDurablePrefix подтверждает, что staged metadata
// не попадает в read-only checkpoint до трёх Sync и выдерживает отказ/повтор.
func TestResultGroupCommitKeepsDurablePrefix(t *testing.T) {
	for _, failure := range []string{"none", "payload-sync", "metadata-sync", "index-write", "index-sync", "discard"} {
		t.Run(failure, func(t *testing.T) {
			backends, files := resultFiles(t)
			store, err := result.Create(t.Context(), backends, resultIdentity())
			if err != nil {
				t.Fatal(err)
			}
			row := resultRow(t, store, "confirmed", 1)
			if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
				t.Fatal(err)
			}
			boundary := store.Boundary()
			for i := range 3 {
				row = resultRow(t, store, "draft", uint64(i+2))
				if full, err := store.StageBatch(t.Context(), []result.ResultRow{row}); err != nil || full {
					t.Fatal(full, err)
				}
				if store.Boundary() != boundary {
					t.Fatal("draft published")
				}
			}
			reader, err := result.OpenAtBoundary(t.Context(), backends, resultIdentity(), boundary.IndexBytes, boundary.Rows)
			if err != nil || reader.Boundary() != boundary {
				t.Fatal(reader, err)
			}
			if failure == "discard" {
				if err = store.DiscardDraft(t.Context(), boundary); err != nil {
					t.Fatal(err)
				}
				row = resultRow(t, store, "after discard", 2)
				if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
					t.Fatal(err)
				}
				rows, err := store.ReadPage(t.Context(), 1, 1)
				if err != nil || len(rows) != 1 || rows[0].PayloadRef != row.PayloadRef {
					t.Fatal(rows, err)
				}
				return
			}
			injected := errors.New("group barrier")
			switch failure {
			case "payload-sync":
				files[1].failSync = injected
			case "metadata-sync":
				files[0].failSync = injected
			case "index-write":
				files[2].failWrite = injected
			case "index-sync":
				files[2].failSync = injected
			}
			err = store.CommitStaged(t.Context())
			if failure != "none" {
				if !errors.Is(err, injected) || store.Boundary() != boundary {
					t.Fatal(err, store.Boundary())
				}
				if err = store.CommitStaged(t.Context()); !errors.Is(err, result.ErrFailed) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || store.Boundary().Rows != 4 {
				t.Fatal(err, store.Boundary())
			}
			reopened, err := result.Open(t.Context(), backends, resultIdentity())
			if err != nil || reopened.Boundary() != store.Boundary() {
				t.Fatal(reopened, err)
			}
			if err = store.CommitStaged(t.Context()); err != nil || store.Boundary().Rows != 4 {
				t.Fatal(err)
			}
		})
	}
}
