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

// TestExportPlanDefinitionIsImmutableAndBounded проверяет protected plan до
// создания output temp, длинный путь metadata, SHA и неизвестную схему.
func TestExportPlanDefinitionIsImmutableAndBounded(t *testing.T) {
	_, _, plan, _ := exportFixture(t, false)
	plan.Destination = "/" + strings.Repeat("\u2028", 19000)
	data, err := result.EncodeExportPlan(plan)
	if err != nil || len(data) <= 64<<10 {
		t.Fatal(len(data), err)
	}
	decoded, err := result.DecodeExportPlan(data)
	if err != nil || decoded != plan {
		t.Fatal(decoded, err)
	}
	corrupt := append([]byte(nil), data...)
	corrupt[len(corrupt)-1] ^= 1
	if _, err = result.DecodeExportPlan(corrupt); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal(err)
	}
	if _, err = result.DecodeExportPlan(append([]byte("UEX9"), data[4:]...)); !errors.Is(err, result.ErrExportSchema) {
		t.Fatal(err)
	}
}

// TestExportSelectionStreamHasExactOrderAndDirectLookup проверяет write/verify
// дискового выбора без полного массива, corruption одного ID и строгий порядок.
func TestExportSelectionStreamHasExactOrderAndDirectLookup(t *testing.T) {
	_, files := resultFiles(t)
	const rows = 100001
	selection, err := result.CreateExportSelection(t.Context(), files[0], 7, 2, resultIdentity(), rows*2, func(emit func(uint64) error) error {
		for id := uint64(0); id < rows; id++ {
			if err := emit(id * 2); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || selection.Rows != rows || selection.All {
		t.Fatal(selection, err)
	}
	reader, err := result.OpenExportSelection(t.Context(), files[0], selection, resultIdentity(), rows*2)
	if err != nil {
		t.Fatal(err)
	}
	before := files[0].readBytes
	if id, err := reader.Row(t.Context(), rows-1); err != nil || id != (rows-1)*2 {
		t.Fatal(id, err)
	}
	if files[0].readBytes-before > 64 {
		t.Fatal("lookup scans old selection", files[0].readBytes-before)
	}
	if _, err = reader.Row(t.Context(), rows); !errors.Is(err, result.ErrInvalid) {
		t.Fatal(err)
	}
	if files[0].maxTransfer > 64<<10 {
		t.Fatal(files[0].maxTransfer)
	}
	if _, err = files[0].file.WriteAt([]byte{99}, 128); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.Row(t.Context(), 0); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal("corruption accepted", err)
	}
	if _, err = result.OpenExportSelection(t.Context(), files[0], selection, resultIdentity(), rows*2); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal(err)
	}
	wrong := selection
	wrong.SHA256 = [32]byte{1}
	if _, err = result.OpenExportSelection(t.Context(), files[0], wrong, resultIdentity(), rows*2); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal(err)
	}
	_, others := resultFiles(t)
	if _, err = result.CreateExportSelection(t.Context(), others[0], 8, 2, resultIdentity(), 10, func(emit func(uint64) error) error {
		if err := emit(5); err != nil {
			return err
		}
		return emit(4)
	}); !errors.Is(err, result.ErrInvalid) {
		t.Fatal("unordered selection", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = reader.Row(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if bytes.Equal(selection.SHA256[:], make([]byte, 32)) {
		t.Fatal("missing selection hash")
	}
}
