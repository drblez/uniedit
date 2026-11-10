//go:build integration && (linux || darwin)

package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestNativeExportTargetResumeNoClobberAndPrivateOwnership проверяет реальные
// каталоги/handles, prefix shrink после resume, публикацию и cleanup без overwrite.
func TestNativeExportTargetResumeNoClobberAndPrivateOwnership(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "native-export-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	destination := filepath.Join(base, "output.txt")
	gate := &recordingGate{}
	target, err := OpenNativeExportTarget(t.Context(), gate, destination, 71, nil, false)
	if target != nil {
		defer target.Close(context.Background())
	}
	if err != nil {
		t.Fatal(err)
	}
	point, err := target.Objects(t.Context())
	if err != nil || point.Bytes != 0 || point.Temp.Validate() != nil || point.Directory.Validate() != nil || point.TransactionDirectory.Validate() != nil {
		t.Fatal(point, err)
	}
	data := []byte("first\nsecond🙂\n")
	if n, err := target.WriteAt(t.Context(), data, 0); err != nil || n != len(data) {
		t.Fatal(n, err)
	}
	if err = target.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	point.Bytes = 6
	point.SHA256 = sha256.Sum256(data[:6])
	// Физически живой предыдущий owner удерживает exclusive lease даже без RPC.
	other, openErr := OpenNativeExportTarget(t.Context(), gate, destination, 71, &point, false)
	if other != nil {
		_ = other.Close(t.Context())
	}
	if openErr == nil {
		t.Fatal("simultaneous export writer admitted")
	}
	if err = target.CloseTemp(t.Context()); err != nil {
		t.Fatal(err)
	}
	other, openErr = OpenNativeExportTarget(t.Context(), gate, destination, 71, &point, false)
	if other != nil {
		_ = other.Close(t.Context())
	}
	if openErr == nil {
		t.Fatal("CloseTemp released owner lease before publication/Wait")
	}
	if err = target.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	target, err = OpenNativeExportTarget(t.Context(), gate, destination, 71, &point, false)
	if target != nil {
		defer target.Close(context.Background())
	}
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 6)
	if n, err := target.ReadAt(t.Context(), got, 0); err != nil || n != len(got) || string(got) != "first\n" {
		t.Fatal(got, n, err)
	}
	if err = target.Shrink(t.Context(), point.Bytes); err != nil {
		t.Fatal(err)
	}
	if err = target.Shrink(t.Context(), point.Bytes+1); !errors.Is(err, ErrInvalid) {
		t.Fatal("growth accepted", err)
	}
	if n, err := target.WriteAt(t.Context(), data[6:], 6); err != nil || n != len(data)-6 {
		t.Fatal(n, err)
	}
	if err = target.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	point.Bytes = uint64(len(data))
	point.SHA256 = sha256.Sum256(data)
	if err = target.CloseTemp(t.Context()); err != nil {
		t.Fatal(err)
	}
	if published, err := target.Published(t.Context(), point); err != nil || published {
		t.Fatal(published, err)
	}
	if status, err := target.Publish(t.Context(), point); err != nil || status != SavePublished {
		t.Fatal(status, err)
	}
	// Обычный Export вызывает SyncPublished сразу после подтверждённого Publish.
	if err = target.SyncPublished(t.Context()); err != nil {
		t.Fatal(err)
	}
	if published, err := target.Published(t.Context(), point); err != nil || !published {
		t.Fatal(published, err)
	}
	if err = target.SyncPublished(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = target.DiscardOwn(t.Context(), point); err != nil {
		t.Fatal(err)
	}
	if err = target.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(destination)
	if err != nil || string(actual) != string(data) {
		t.Fatal(actual, err)
	}
	if len(gate.active) != 0 {
		t.Fatal("descriptors leaked", gate.active)
	}
	for _, call := range gate.calls {
		if call.Bytes > 256<<10 {
			t.Fatal(call)
		}
	}
}

// TestNativeExportDiscardAfterPartialCleanup моделирует crash после unlink
// temp/lease/rmdir: новый owner получает OS lock и удаляет только свой остаток.
func TestNativeExportDiscardAfterPartialCleanup(t *testing.T) {
	for _, stage := range []string{"temp", "lease", "directory"} {
		t.Run(stage, func(t *testing.T) {
			base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "export-discard-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(base)
			path := filepath.Join(base, "output.txt")
			gate := &recordingGate{}
			target, err := OpenNativeExportTarget(t.Context(), gate, path, 73, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			point, err := target.Objects(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			point.SHA256 = sha256.Sum256(nil)
			if err = target.Sync(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err = target.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(base, ".uniedit-export-0000000000000049")
			if err = os.Remove(filepath.Join(dir, "output.tmp")); err != nil {
				t.Fatal(err)
			}
			if stage != "temp" {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 1 {
					t.Fatal(entries)
				}
				if err = os.Remove(filepath.Join(dir, entries[0].Name())); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "directory" {
				if err = os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
			target, err = OpenNativeExportTarget(t.Context(), gate, path, 73, &point, true)
			if target != nil {
				defer target.Close(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = target.DiscardOwn(t.Context(), point); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cleanup incomplete", err)
			}
			if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("destination created", err)
			}
		})
	}
}

// TestNativeExportTargetRejectsSubstitution проверяет чужое назначение, symlink,
// неверные identities и отказ IOGate до усечения собственного префикса.
func TestNativeExportTargetRejectsSubstitution(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("UNIEDIT_TEST_LOCAL_DIR"), "native-export-conflict-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	destination := filepath.Join(base, "output.txt")
	gate := &recordingGate{}
	target, err := OpenNativeExportTarget(t.Context(), gate, destination, 72, nil, false)
	if target != nil {
		defer target.Close(context.Background())
	}
	if err != nil {
		t.Fatal(err)
	}
	point, err := target.Objects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	point.Bytes = 3
	point.SHA256 = sha256.Sum256([]byte("own"))
	if _, err = target.WriteAt(t.Context(), []byte("own"), 0); err != nil {
		t.Fatal(err)
	}
	if err = target.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	gate.deny = ShrinkCall
	if err = target.Shrink(t.Context(), 1); err == nil {
		t.Fatal("gate bypass")
	}
	gate.deny = ""
	if err = os.WriteFile(destination, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = target.CloseTemp(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status, err := target.Publish(t.Context(), point); !errors.Is(err, ErrExportTargetConflict) || status == SavePublished {
		t.Fatal(status, err)
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "foreign" {
		t.Fatal(data, err)
	}
	if err = target.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	wrong := point
	wrong.TransactionDirectory = source.FileIdentity{System: point.Directory.System, FileLow: 99999}
	other, err := OpenNativeExportTarget(t.Context(), gate, destination, 72, &wrong, false)
	if other != nil {
		_ = other.Close(t.Context())
	}
	if !errors.Is(err, ErrExportTargetConflict) {
		t.Fatal("wrong transaction accepted", err)
	}
	if err = os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(base, "missing"), destination); err != nil {
		t.Fatal(err)
	}
	other, err = OpenNativeExportTarget(t.Context(), gate, destination, 72, &point, true)
	if other != nil {
		defer other.Close(context.Background())
	}
	if err == nil {
		if _, err = other.Published(t.Context(), point); err == nil {
			t.Fatal("symlink accepted")
		}
	}
}
