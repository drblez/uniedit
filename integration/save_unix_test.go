//go:build integration && (linux || darwin)

package integration_test

import (
	"context"
	"crypto/sha256"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"os"
	"path/filepath"
	"testing"
)

type saveGate struct {
	next   uint64
	active map[uint64]bool
	calls  []platform.IOCall
	hook   func(platform.IOCall, func() error) error
}

func (g *saveGate) AcquireFile(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(g.active) >= 16 {
		return 0, platform.ErrInvalid
	}
	if g.active == nil {
		g.active = map[uint64]bool{}
	}
	g.next++
	g.active[g.next] = true
	return g.next, nil
}
func (g *saveGate) ReleaseFile(id uint64) { delete(g.active, id) }
func (g *saveGate) Do(ctx context.Context, c platform.IOCall, action func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !g.active[c.Handle] {
		return platform.ErrInvalid
	}
	g.calls = append(g.calls, c)
	if g.hook != nil {
		return g.hook(c, action)
	}
	return action()
}
func localSaveFixture(t *testing.T) (string, string, *saveGate, source.SourceVersion) {
	t.Helper()
	base := os.Getenv("UNIEDIT_TEST_LOCAL_DIR")
	if !filepath.IsAbs(base) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_LOCAL_DIR на локальном поддерживаемом томе")
	}
	dir, err := os.MkdirTemp(base, "uniedit-native-save-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(dir, "Юникод data.txt")
	before := []byte("старый\r\n")
	if err = os.WriteFile(path, before, 0640); err != nil {
		t.Fatal(err)
	}
	gate := &saveGate{}
	file, err := platform.OpenLocalSource(context.Background(), gate, path)
	if err != nil {
		t.Fatal(err)
	}
	metadata := file.Metadata()
	if err = file.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return dir, path, gate, source.SourceVersion{Generation: 1, Identity: metadata.Identity, Size: metadata.Size, Modified: metadata.Modified, HasFullHash: true, FullHash: sha256.Sum256(before)}
}
