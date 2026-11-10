//go:build integration

package integration_test

import (
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/result"
)

// TestExportRegistryRetainsPinsAcrossFaults проверяет создание namespace, второй
// слот release, отказ записи/Sync и сохранение реальных старых удержаний на диске.
func TestExportRegistryRetainsPinsAcrossFaults(t *testing.T) {
	_, files := resultFiles(t)
	directorySync := 0
	syncDirectory := func(ctx context.Context) error { directorySync++; return ctx.Err() }
	registry, err := result.OpenExportRegistry(t.Context(), files[0], syncDirectory)
	if err != nil {
		t.Fatal(err)
	}
	first, err := registry.Reserve(t.Context(), resultIdentity())
	if err != nil || first.ID != 2 || first.Released {
		t.Fatal(first, err)
	}
	second, err := registry.Reserve(t.Context(), resultIdentity())
	if err != nil || second.ID != 3 {
		t.Fatal(second, err)
	}
	if pinned, err := registry.PinnedGeneration(t.Context(), first.Store.Generation); err != nil || !pinned {
		t.Fatal(pinned, err)
	}
	files[0].shortWrite = true
	if err = registry.Release(t.Context(), first.ID); err == nil {
		t.Fatal("short write ignored")
	}
	files[0].shortWrite = false
	if _, err = registry.Reserve(t.Context(), resultIdentity()); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal("failed owner reused", err)
	}
	registry, err = result.OpenExportRegistry(t.Context(), files[0], syncDirectory)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := registry.Entry(t.Context(), first.ID)
	if err != nil || entry.Released || entry.Store != first.Store {
		t.Fatal(entry, err)
	}
	if err = registry.Release(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if err = registry.Release(t.Context(), first.ID); err != nil {
		t.Fatal("release not idempotent", err)
	}
	registry, err = result.OpenExportRegistry(t.Context(), files[0], syncDirectory)
	if err != nil {
		t.Fatal(err)
	}
	page, err := registry.ReadPage(t.Context(), 0, 64)
	if err != nil || len(page) != 2 || !page[0].Released || page[1].Released {
		t.Fatal(page, err)
	}
	if pinned, err := registry.PinnedGeneration(t.Context(), first.Store.Generation); err != nil || !pinned {
		t.Fatal("other pin lost", pinned, err)
	}
	if err = registry.Release(t.Context(), second.ID); err != nil {
		t.Fatal(err)
	}
	if pinned, err := registry.PinnedGeneration(t.Context(), first.Store.Generation); err != nil || pinned {
		t.Fatal(pinned, err)
	}
	if directorySync < 4 {
		t.Fatal("directory not durable", directorySync)
	}
	if files[0].maxTransfer > 256<<10 {
		t.Fatal(files[0].maxTransfer)
	}
}

// TestExportRegistryRefusesUnknownSchemaAndTornLastReservation сохраняет старые
// записи/namespace при оборванном append и не снимает неизвестное удержание GC.
func TestExportRegistryRefusesUnknownSchemaAndTornLastReservation(t *testing.T) {
	_, files := resultFiles(t)
	syncDirectory := func(ctx context.Context) error { return ctx.Err() }
	registry, err := result.OpenExportRegistry(t.Context(), files[0], syncDirectory)
	if err != nil {
		t.Fatal(err)
	}
	first, err := registry.Reserve(t.Context(), resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Reserve(t.Context(), resultIdentity()); err != nil {
		t.Fatal(err)
	}
	// Второй ID остаётся зарезервированным, но не получает поддельного store ID.
	if err = files[0].file.Truncate(64 + 256 + 23); err != nil {
		t.Fatal(err)
	}
	registry, err = result.OpenExportRegistry(t.Context(), files[0], syncDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := registry.Entry(t.Context(), first.ID); err != nil || entry != first {
		t.Fatal(entry, err)
	}
	if _, err = registry.Entry(t.Context(), 3); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal(err)
	}
	if _, err = registry.PinnedGeneration(t.Context(), 9999); !errors.Is(err, result.ErrExportRecovery) {
		t.Fatal("unknown pin ignored", err)
	}
	third, err := registry.Reserve(t.Context(), resultIdentity())
	if err != nil || third.ID != 4 {
		t.Fatal("namespace reused", third, err)
	}
	if _, err = files[0].file.WriteAt([]byte("UER9"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err = result.OpenExportRegistry(t.Context(), files[0], syncDirectory); !errors.Is(err, result.ErrExportSchema) {
		t.Fatal(err)
	}
}
