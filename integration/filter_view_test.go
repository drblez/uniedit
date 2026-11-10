//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestFilterSourceVisibilityCopyAndHiddenEdit связывает controlled I/O, strict
// scanner, bitmap/context, копирование и запрет hidden диапазона без изменения
// source bytes. Native identity отдельно проверяет Qt FilterEmptyAndReset.
func TestFilterSourceVisibilityCopyAndHiddenEdit(t *testing.T) {
	f := newRemoteMatchFixture(t)
	original := []byte("head\nERROR disk\nnear\nERROR net\nend\n")
	path := filepath.Join(t.TempDir(), "filter.log")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	raw := f.line
	writeRemoteMatchText(t, f.ctx, raw, string(original))
	version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: uint64(len(original))}
	input, err := search.NewFileInput(search.SearchVersion{DocumentID: 1, RootID: 11, Revision: 2, Source: &version}, 11, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, raw, func(ctx context.Context) error { return ctx.Err() }, f.pattern)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	// Уникальные cache objects закреплены за controlled Bulk worker этой fixture.
	data, err := dir.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 10, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	index, err := dir.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 11, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	identity := view.VisibilityIdentity{FilterID: 3, Generation: 7, RootID: 11, Revision: 2}
	writer, err := view.NewVisibilityWriter(f.ctx, identity, 6, data, index)
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Append(f.ctx, view.VisibilityPage{Generation: 7, FirstSourceLine: 1, Count: 6, Kind: view.VisibilityBitmap, VisibleCount: 2, Bits: []byte{0x0a}}); err != nil {
		t.Fatal(err)
	}
	mask, err := writer.Commit(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var copied bytes.Buffer
	err = view.StreamVisibleSelection(f.ctx, input, mask, 0, uint64(len(original)), func(p []byte) error { _, e := copied.Write(p); return e })
	if err != nil || copied.String() != "ERROR disk\nERROR net\n" {
		t.Fatal(copied.String(), err)
	}
	if err = view.ValidateVisibleEdit(f.ctx, input, mask, 5, 10); err != nil {
		t.Fatal("visible edit", err)
	}
	if err = view.ValidateVisibleEdit(f.ctx, input, mask, 5, 35); !errors.Is(err, view.ErrHiddenRange) {
		t.Fatal("hidden edit accepted", err)
	}
	if err = view.ValidateVisibleEdit(f.ctx, input, mask, 0, 0); !errors.Is(err, view.ErrHiddenRange) {
		t.Fatal("hidden cursor", err)
	}
	actual := make([]byte, len(original))
	if n, err := raw.ReadAt(f.ctx, actual, 0); err != nil || n != len(actual) || sha256.Sum256(actual) != sha256.Sum256(original) {
		t.Fatal("source changed", err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(onDisk) != sha256.Sum256(original) {
		t.Fatal("disk changed", err)
	}
}
