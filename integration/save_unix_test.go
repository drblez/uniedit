//go:build integration && (linux || darwin)

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

type saveRecorder func(context.Context, platform.SaveEvidence) error

func (r saveRecorder) RecordSave(ctx context.Context, e platform.SaveEvidence) error {
	return r(ctx, e)
}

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
	if metadata.Volume != source.Btrfs && metadata.Volume != source.Ext4 && metadata.Volume != source.APFS {
		t.Fatal("неподдерживаемый том стенда", metadata.Volume)
	}
	if err = file.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return dir, path, gate, source.SourceVersion{Generation: 1, Identity: metadata.Identity, Size: metadata.Size, Modified: metadata.Modified, HasFullHash: true, FullHash: sha256.Sum256(before)}
}
func saveImage() app.SaveImage {
	return app.SaveImage{Snapshot: document.DocumentSnapshot{ID: 1, RootID: 2, Revision: 2, Mode: document.EditWindowed, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.CRLF}}, Stream: func(ctx context.Context, emit func([]byte) error) error { return emit([]byte("новый🙂\r\n")) }}
}
func TestUnixSaveNativeReplaceAndNewNoClobber(t *testing.T) {
	for _, existing := range []bool{true, false} {
		dir, path, gate, expected := localSaveFixture(t)
		if !existing {
			path = filepath.Join(dir, "новый.txt")
			expected = source.SourceVersion{}
		}
		options := platform.SaveOptions{Existing: existing, Expected: expected}
		var evidence []platform.SaveEvidence
		backend, err := platform.OpenUnixSave(context.Background(), gate, path, 42, saveRecorder(func(_ context.Context, e platform.SaveEvidence) error { evidence = append(evidence, e); return nil }))
		if err != nil {
			t.Fatal(err)
		}
		result, err := app.RunSave(context.Background(), 42, saveImage(), options, backend)
		if err != nil || result.Outcome != app.SaveSucceeded {
			t.Fatal(result, err)
		}
		if len(evidence) != 5 || !evidence[2].Armed || evidence[2].Stage != platform.SaveVersionChecked || evidence[4].Stage != platform.SaveDurable {
			t.Fatal("manifest порядок", evidence)
		}
		actual, err := os.ReadFile(path)
		if err != nil || string(actual) != "новый🙂\r\n" {
			t.Fatal(string(actual), err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if existing {
			mode = 0640
		}
		if info.Mode().Perm() != mode {
			t.Fatal("права изменены", info.Mode())
		}
		if existing {
			backup, err := os.ReadFile(filepath.Join(dir, evidence[4].Backup))
			if err != nil || string(backup) != "старый\r\n" {
				t.Fatal("backup утрачен", string(backup), err)
			}
		}
		if err = backend.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(gate.active) != 0 {
			t.Fatal("утечка дескрипторов", gate.active)
		}
	}
}
func TestUnixSaveNativeFaultsDoNotLoseOriginalOrBackup(t *testing.T) {
	for _, scenario := range []string{"version", "permissions", "sync-temp", "rename-denied", "rename-reply-lost", "directory-sync", "manifest-armed", "hardlink", "no-clobber"} {
		t.Run(scenario, func(t *testing.T) {
			dir, path, gate, expected := localSaveFixture(t)
			options := platform.SaveOptions{Existing: true, Expected: expected}
			if scenario == "version" {
				if err := os.WriteFile(path, []byte("внешний"), 0640); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "hardlink" {
				if err := os.Link(path, filepath.Join(dir, "другая-ссылка")); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "no-clobber" {
				path = filepath.Join(dir, "new.txt")
				options = platform.SaveOptions{}
			}
			injected := errors.New("управляемый отказ")
			var last platform.SaveEvidence
			recorder := saveRecorder(func(_ context.Context, e platform.SaveEvidence) error {
				last = e
				if scenario == "manifest-armed" && e.Armed {
					return injected
				}
				if scenario == "permissions" && e.Stage == platform.SaveVersionChecked && !e.Armed {
					if err := os.Chmod(path, 0600); err != nil {
						return err
					}
				}
				return nil
			})
			backend, err := platform.OpenUnixSave(context.Background(), gate, path, 43, recorder)
			if err != nil {
				t.Fatal(err)
			}
			gate.hook = func(call platform.IOCall, action func() error) error {
				if scenario == "sync-temp" && call.Kind == platform.SyncCall {
					return injected
				}
				if scenario == "rename-denied" && call.Publishing {
					return injected
				}
				if scenario == "rename-reply-lost" && call.Publishing {
					if err := action(); err != nil {
						return err
					}
					return injected
				}
				if scenario == "directory-sync" && call.ConfirmsDurability {
					return injected
				}
				if scenario == "no-clobber" && call.Publishing {
					if err := os.WriteFile(path, []byte("чужой"), 0600); err != nil {
						return err
					}
				}
				return action()
			}
			result, err := app.RunSave(context.Background(), 43, saveImage(), options, backend)
			if err == nil || result.Outcome == app.SaveSucceeded {
				t.Fatal("отказ выдан за Saved", result)
			}
			want := "старый\r\n"
			if scenario == "version" {
				want = "внешний"
			}
			if scenario == "no-clobber" {
				want = "чужой"
				if result.Outcome != app.SaveConflict {
					t.Fatal(result)
				}
			}
			if scenario == "rename-reply-lost" || scenario == "directory-sync" {
				want = "новый🙂\r\n"
				if result.Outcome != app.SaveDurabilityUncertain {
					t.Fatal(result)
				}
				backup, err := os.ReadFile(filepath.Join(dir, last.Backup))
				if err != nil || string(backup) != "старый\r\n" {
					t.Fatal("потерян backup", err)
				}
			}
			actual, err := os.ReadFile(path)
			if err != nil || string(actual) != want {
				t.Fatal(string(actual), want, err, result)
			}
			gate.hook = nil
			if err = backend.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(gate.active) != 0 {
				t.Fatal("дескрипторы не освобождены", gate.active)
			}
		})
	}
}

func TestUnixSaveBackupIsIndependentFromPreviouslyOpenedWriter(t *testing.T) {
	dir, path, gate, expected := localSaveFixture(t)
	old, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := old.Close(); err != nil {
			t.Error(err)
		}
	}()
	var evidence platform.SaveEvidence
	backend, err := platform.OpenUnixSave(context.Background(), gate, path, 60, saveRecorder(func(_ context.Context, e platform.SaveEvidence) error { evidence = e; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	result, err := app.RunSave(context.Background(), 60, saveImage(), platform.SaveOptions{Existing: true, Expected: expected}, backend)
	if err != nil || result.Outcome != app.SaveSucceeded {
		t.Fatal(result, err)
	}
	if _, err = old.WriteAt([]byte("внешний"), 0); err != nil {
		t.Fatal(err)
	}
	if err = old.Sync(); err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(filepath.Join(dir, evidence.Backup))
	if err != nil || string(backup) != "старый\r\n" {
		t.Fatal("backup изменён через прежний fd", string(backup), err)
	}
	if evidence.BackupIdentity == expected.Identity {
		t.Fatal("backup ссылается на прежний inode")
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "новый🙂\r\n" {
		t.Fatal(string(current), err)
	}
	if err = backend.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
