//go:build integration

package integration_test

import (
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/result"
)

// TestResultResumeTrimsOnlyAuthorizedTail проверяет старый checkpoint после
// более нового Commit, запрет pins/живого owner и повтор после каждого отказа trim.
func TestResultResumeTrimsOnlyAuthorizedTail(t *testing.T) {
	for _, step := range []string{"none", "authorization", "index-shrink", "index-sync", "metadata-shrink", "metadata-sync", "payload-shrink", "payload-sync"} {
		t.Run(step, func(t *testing.T) {
			files, raw := resultFiles(t)
			store, err := result.Create(t.Context(), files, resultIdentity())
			if err != nil {
				t.Fatal(err)
			}
			row := resultRow(t, store, "confirmed", 1)
			if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
				t.Fatal(err)
			}
			boundary := store.Boundary()
			row = resultRow(t, store, "not checkpointed", 2)
			if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
				t.Fatal(err)
			}
			later := store.Boundary()
			view, err := result.OpenAtBoundary(t.Context(), files, resultIdentity(), boundary.IndexBytes, boundary.Rows)
			if err != nil || view.Boundary() != boundary || !view.Stats().ReadOnly {
				t.Fatal(view, err)
			}
			if rows, err := view.ReadPage(t.Context(), 0, 256); err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			fault := errors.New("управляемый отказ восстановления")
			index := -1
			switch step {
			case "index-shrink", "index-sync":
				index = 2
			case "metadata-shrink", "metadata-sync":
				index = 0
			case "payload-shrink", "payload-sync":
				index = 1
			}
			if index >= 0 {
				if step[len(step)-4:] == "sync" {
					raw[index].failSync = fault
				} else {
					raw[index].failShrink = fault
				}
			}
			authorized := 0
			authorize := func(ctx context.Context, identity result.Identity, b result.Boundary) error {
				if ctx.Err() != nil || identity != resultIdentity() || b != boundary {
					t.Fatal(identity, b, ctx.Err())
				}
				authorized++
				if step == "authorization" {
					return fault
				}
				return nil
			}
			resumed, err := result.Resume(t.Context(), files, resultIdentity(), boundary.IndexBytes, boundary.Rows, authorize)
			if authorized != 1 {
				t.Fatal(authorized)
			}
			if step != "none" {
				if resumed != nil || !errors.Is(err, fault) {
					t.Fatal(resumed, err)
				}
				if step == "authorization" {
					for i, size := range []uint64{later.MetadataBytes, later.PayloadBytes, later.IndexBytes} {
						actual, _ := raw[i].Size(t.Context())
						if actual != size {
							t.Fatal(i, actual, size)
						}
					}
				}
				for _, file := range raw {
					file.failSync, file.failShrink = nil, nil
				}
				// Новый осмотр owner/pins обязателен даже после частичного trim.
				resumed, err = result.Resume(t.Context(), files, resultIdentity(), boundary.IndexBytes, boundary.Rows, func(context.Context, result.Identity, result.Boundary) error { return nil })
			}
			if err != nil || resumed.Boundary() != boundary || resumed.Stats().ReadOnly || resumed.Stats().Tail {
				t.Fatal(resumed, err)
			}
			row = resultRow(t, resumed, "after restart", 3)
			if err = resumed.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
				t.Fatal(err)
			}
			rows, err := resumed.ReadPage(t.Context(), 0, 256)
			if err != nil || len(rows) != 2 || rows[0].SourceLine != 1 || rows[1].SourceLine != 3 {
				t.Fatal(rows, err)
			}
		})
	}
}

// TestResultResumeValidatesBeforeAuthorization отклоняет повреждение старой
// metadata до выдачи разрешения и первого усечения, даже при целой последней порции.
func TestResultResumeValidatesBeforeAuthorization(t *testing.T) {
	files, raw := resultFiles(t)
	store, err := result.Create(t.Context(), files, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	row := resultRow(t, store, "first", 1)
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	first := store.Boundary()
	row = resultRow(t, store, "second", 2)
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	b := store.Boundary()
	if _, err = raw[0].file.WriteAt([]byte("!"), int64(first.MetadataBytes-1)); err != nil {
		t.Fatal(err)
	}
	_, err = result.Resume(t.Context(), files, resultIdentity(), b.IndexBytes, b.Rows, func(context.Context, result.Identity, result.Boundary) error {
		t.Fatal("повреждённый префикс допущен")
		return nil
	})
	if !errors.Is(err, result.ErrCorrupt) {
		t.Fatal(err)
	}
}
