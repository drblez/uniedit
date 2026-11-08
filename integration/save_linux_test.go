//go:build integration && linux

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"golang.org/x/sys/unix"
)

func TestLinuxSaveRefusesXattrsAndSymlinkWithoutPublishing(t *testing.T) {
	for _, scenario := range []string{"xattr", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
			dir, path, gate, version := localSaveFixture(t)
			original := path
			if scenario == "xattr" {
				if err := unix.Setxattr(path, "user.uniedit-test", []byte("keep"), 0); err != nil {
					t.Fatal(err)
				}
			} else {
				path = filepath.Join(dir, "link.txt")
				if err := os.Symlink(original, path); err != nil {
					t.Fatal(err)
				}
			}
			backend, err := platform.OpenUnixSave(context.Background(), gate, path, 50, saveRecorder(func(context.Context, platform.SaveEvidence) error { return nil }))
			if err != nil {
				t.Fatal(err)
			}
			result, err := app.RunSave(context.Background(), 50, saveImage(), platform.SaveOptions{Existing: true, Expected: version}, backend)
			if !errors.Is(err, platform.ErrSaveAsRequired) || result.Outcome != app.SaveFailedBeforePublish {
				t.Fatal(result, err)
			}
			data, err := os.ReadFile(original)
			if err != nil || string(data) != "старый\r\n" {
				t.Fatal(string(data), err)
			}
			for _, call := range gate.calls {
				if call.Publishing {
					t.Fatal("небезопасная публикация начата")
				}
			}
			if err = backend.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(gate.active) != 0 {
				t.Fatal(gate.active)
			}
		})
	}
}
func TestLinuxSaveUnknownFilesystemRefusesBeforeTemp(t *testing.T) {
	gate := &saveGate{}
	path := filepath.Join(t.TempDir(), "unknown.txt")
	var stat unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(path), &stat); err != nil {
		t.Fatal(err)
	}
	if uint64(stat.Type) != unix.TMPFS_MAGIC {
		t.Skip("проверка требует локальный tmpfs, как /tmp текущего хоста")
	}
	backend, err := platform.OpenUnixSave(context.Background(), gate, path, 51, saveRecorder(func(context.Context, platform.SaveEvidence) error { return nil }))
	if !errors.Is(err, platform.ErrSaveAsRequired) || backend == nil {
		t.Fatal(err)
	}
	if _, err = backend.CreateTemp(context.Background()); !errors.Is(err, platform.ErrInvalid) {
		t.Fatal("capability после отказа осталась writable", err)
	}
	if err = backend.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(gate.active) != 0 {
		t.Fatal(gate.active)
	}
}
