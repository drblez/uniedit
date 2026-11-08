//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
)

type generationFixture struct {
	g                  *session.Generations
	recovery           *session.RecoveryResult
	input              session.RecoveryInput
	oldWaits, newWaits int
	waitFailure        error
}

func makeGenerationFixture(t *testing.T) *generationFixture {
	t.Helper()
	ctx := context.Background()
	f := makeRecoveryFixture(t)
	input := f.input(t)
	recovered, err := session.RecoverRootHistory(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	h := recovered.History.Snapshot()
	heads := session.GenerationHeads{Root: recovered.Root.Reference(), History: recovered.History.Reference(), Catalogue: recovered.Catalogue.Reference(), SavedRoot: f.heads[1].root, Revision: h.Revision, Sequence: h.DurableSeq}
	result := &generationFixture{recovery: recovered, input: input}
	result.g, err = session.NewGenerations(7, 1, heads, recovered.Pages, recoveryOwner(func(ctx context.Context) error {
		result.oldWaits++
		// Wait выполняется вне registry mutex.
		if _, err := result.g.Capture(); err != nil {
			return err
		}
		if result.waitFailure != nil {
			return result.waitFailure
		}
		return ctx.Err()
	}))
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func (f *generationFixture) compaction(t *testing.T) session.CompactionInput {
	t.Helper()
	return session.CompactionInput{Destination: newEditorPages(t), Marks: newEditorPages(t), WAL: newEditorPages(t), Manifest: newEditorPages(t), NextGeneration: 2, WALID: 2, Open: f.input.Open, Owner: recoveryOwner(func(ctx context.Context) error { f.newWaits++; return ctx.Err() })}
}
func (f *generationFixture) pin(t *testing.T) document.SnapshotLease {
	t.Helper()
	s, err := f.g.Capture()
	if err != nil {
		t.Fatal(err)
	}
	pin, err := f.g.PinSnapshot(context.Background(), document.SnapshotReferences{DocumentID: 7, Root: s.Heads().Root, History: s.Heads().History, Storage: f.recovery.Pages})
	if err != nil {
		t.Fatal(err)
	}
	return pin
}
func TestGenerationsCompactActivateAndWaitForPhysicalSnapshotBeforeGC(t *testing.T) {
	ctx := context.Background()
	f := makeGenerationFixture(t)
	pin := f.pin(t)
	before, err := os.ReadFile(f.input.Draft.(*actionPageBackend).file.Name())
	if err != nil {
		t.Fatal(err)
	}
	input := f.compaction(t)
	verified := map[uint64]uint64{}
	input.VerifyProgress = func(progress session.StoreVerification) error {
		if progress.Bytes > progress.Total || progress.Bytes < verified[progress.StoreID] {
			t.Fatal("некорректный прогресс")
		}
		verified[progress.StoreID] = progress.Bytes
		return nil
	}
	prepared, err := f.g.PrepareCompaction(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(verified) != 5 {
		t.Fatal("прогресс raw stores потерян", verified)
	}
	manifest, err := session.ReadGenerationManifest(ctx, input.Manifest)
	if err != nil || manifest != prepared.Manifest() || manifest.Generation != 2 || manifest.Heads.Sequence != 7 || prepared.ManifestHash() == ([32]byte{}) {
		t.Fatal(manifest, err)
	}
	base := prepared.WAL().Base()
	if base.Generation != 2 || base.Root != manifest.Heads.Root || base.History != manifest.Heads.History || base.Sequence != manifest.Heads.Sequence {
		t.Fatal(base)
	}
	if prepared.Stats().Discarded == 0 {
		t.Fatal("orphan metadata не освобождены")
	}
	if _, err = document.LoadRoot(ctx, prepared.Pages(), manifest.Heads.SavedRoot); err != nil {
		t.Fatal(err)
	}
	h, err := document.LoadHistory(ctx, prepared.Pages(), manifest.Heads.History)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if err = h.Undo(ctx, h.Snapshot().Revision); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		if err = h.Redo(ctx, h.Snapshot().Revision); err != nil {
			t.Fatal(err)
		}
	}
	err = f.g.Activate(ctx, prepared, func(ctx context.Context, p *session.PreparedGeneration) (session.GenerationActivation, error) {
		snapshot, err := f.g.Capture()
		if err != nil || snapshot.Generation() != 1 {
			t.Fatal(snapshot, err)
		}
		if _, err = f.g.BeginMutation(snapshot); !errors.Is(err, document.ErrBusy) {
			t.Fatal(err)
		}
		if err = f.g.Collect(ctx, 1, func(context.Context, document.DocumentID, uint64) error { t.Fatal("active удалён"); return nil }); !errors.Is(err, document.ErrBusy) {
			t.Fatal(err)
		}
		return session.GenerationActivatedDurably, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	active, err := f.g.Capture()
	if err != nil || active.Generation() != 2 || active.Heads() != manifest.Heads {
		t.Fatal(active, err)
	}
	removed := 0
	remove := func(ctx context.Context, id document.DocumentID, generation uint64) error {
		removed++
		if f.oldWaits == 0 || id != 7 || generation != 1 {
			t.Fatal("неверный GC", id, generation)
		}
		return nil
	}
	if err = f.g.Collect(ctx, 1, remove); !errors.Is(err, document.ErrBusy) || f.oldWaits != 0 || removed != 0 {
		t.Fatal(err)
	}
	// Одинаковые логические refs не разрешают pin прежнего физического backend.
	if _, err = f.g.PinSnapshot(ctx, document.SnapshotReferences{DocumentID: 7, Root: active.Heads().Root, History: active.Heads().History, Storage: f.recovery.Pages}); !errors.Is(err, document.ErrStale) {
		t.Fatal(err)
	}
	nextPin, err := f.g.PinSnapshot(ctx, document.SnapshotReferences{DocumentID: 7, Root: active.Heads().Root, History: active.Heads().History, Storage: prepared.Pages()})
	if err != nil {
		t.Fatal(err)
	}
	if err = pin.Release(); err != nil {
		t.Fatal(err)
	}
	f.waitFailure = errors.New("owner ещё работает")
	if err = f.g.Collect(ctx, 1, remove); err == nil || removed != 0 {
		t.Fatal("удалено до Wait", err)
	}
	f.waitFailure = nil
	if err = f.g.Collect(ctx, 1, remove); err != nil || removed != 1 {
		t.Fatal(err)
	}
	if err = pin.Release(); err != nil {
		t.Fatal("повторный Release", err)
	}
	if err = nextPin.Release(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(f.input.Draft.(*actionPageBackend).file.Name())
	if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("исходное поколение изменено", err)
	}
}
func TestGenerationsRejectStaleBusyAndIncompletePreparation(t *testing.T) {
	for _, scenario := range []string{"busy", "stale", "metadata-sync", "wal-sync", "manifest-sync", "cancel", "progress", "raw-progress", "raw-corrupt"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := makeGenerationFixture(t)
			input := f.compaction(t)
			snapshot, err := f.g.Capture()
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "metadata-sync":
				input.Destination.(*actionPageBackend).failSync = true
			case "wal-sync":
				input.WAL.(*actionPageBackend).failSync = true
			case "manifest-sync":
				input.Manifest.(*actionPageBackend).failSync = true
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "progress":
				input.Progress = func(document.CompactStats) error { return errors.New("остановлено") }
			case "raw-progress":
				input.VerifyProgress = func(session.StoreVerification) error { return context.Canceled }
			case "raw-corrupt":
				input.Open = func(context.Context, document.StoreDescriptor) (session.StoreFile, error) { return nil, os.ErrNotExist }
			}
			candidate, err := f.g.PrepareCompaction(ctx, input)
			if scenario != "busy" && scenario != "stale" {
				if err == nil || candidate != nil {
					t.Fatal("непроверенное поколение готово", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			mutation, err := f.g.BeginMutation(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			publish := func(context.Context, *session.PreparedGeneration) (session.GenerationActivation, error) {
				t.Fatal("publisher вызван")
				return session.GenerationActivationUnknown, nil
			}
			if err = f.g.Activate(ctx, candidate, publish); !errors.Is(err, document.ErrBusy) {
				t.Fatal(err)
			}
			if scenario == "busy" {
				if err = mutation.Abort(false); err != nil {
					t.Fatal(err)
				}
				return
			}
			heads := snapshot.Heads()
			// Продвижение stamp даже при unchanged heads инвалидирует ранний draft.
			if err = mutation.Complete(heads); err != nil {
				t.Fatal(err)
			}
			if err = f.g.Activate(ctx, candidate, publish); !errors.Is(err, document.ErrStale) {
				t.Fatal(err)
			}
		})
	}
}
func TestGenerationsPublicationOutcomesAndQuarantine(t *testing.T) {
	for _, scenario := range []string{"not-published", "unknown", "success-with-error", "panic", "remove-failed"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			f := makeGenerationFixture(t)
			candidate, err := f.g.PrepareCompaction(ctx, f.compaction(t))
			if err != nil {
				t.Fatal(err)
			}
			err = f.g.Activate(ctx, candidate, func(context.Context, *session.PreparedGeneration) (session.GenerationActivation, error) {
				switch scenario {
				case "not-published":
					return session.GenerationNotActivated, os.ErrPermission
				case "unknown":
					return session.GenerationActivationUnknown, os.ErrDeadlineExceeded
				case "success-with-error":
					return session.GenerationActivatedDurably, os.ErrDeadlineExceeded
				case "panic":
					panic("секретный текст")
				}
				return session.GenerationActivatedDurably, nil
			})
			if scenario == "not-published" {
				if !errors.Is(err, os.ErrPermission) {
					t.Fatal(err)
				}
				current, err := f.g.Capture()
				if err != nil || current.Generation() != 1 {
					t.Fatal(err)
				}
				removed := false
				if err = f.g.Collect(ctx, 2, func(context.Context, document.DocumentID, uint64) error { removed = true; return nil }); err != nil || !removed || f.newWaits != 1 {
					t.Fatal(err)
				}
				return
			}
			if scenario == "remove-failed" {
				if err != nil {
					t.Fatal(err)
				}
				if err = f.g.Collect(ctx, 1, func(context.Context, document.DocumentID, uint64) error { return os.ErrPermission }); !errors.Is(err, os.ErrPermission) {
					t.Fatal(err)
				}
				if err = f.g.Collect(ctx, 1, func(context.Context, document.DocumentID, uint64) error {
					t.Fatal("повторное удаление")
					return nil
				}); !errors.Is(err, session.ErrGenerationUncertain) {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, session.ErrGenerationUncertain) {
				t.Fatal(err)
			}
			if scenario == "panic" {
				_, trace := diagnostics.FromError(err)
				if len(trace.Frames()) == 0 || strings.Contains(err.Error(), "секретный") {
					t.Fatal("нет безопасной диагностики", err)
				}
			}
			if _, err = f.g.Capture(); !errors.Is(err, session.ErrGenerationUncertain) {
				t.Fatal(err)
			}
			for _, generation := range []uint64{1, 2} {
				if err = f.g.Collect(ctx, generation, func(context.Context, document.DocumentID, uint64) error {
					t.Fatal("quarantine удалён")
					return nil
				}); !errors.Is(err, session.ErrGenerationUncertain) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestGenerationsGCPanicQuarantinesAndRetainsSafeTrace(t *testing.T) {
	for _, where := range []string{"wait", "remove"} {
		t.Run(where, func(t *testing.T) {
			ctx := context.Background()
			f := makeGenerationFixture(t)
			input := f.compaction(t)
			if where == "wait" {
				input.Owner = recoveryOwner(func(context.Context) error { panic("секрет") })
			}
			candidate, err := f.g.PrepareCompaction(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.g.Activate(ctx, candidate, func(context.Context, *session.PreparedGeneration) (session.GenerationActivation, error) {
				return session.GenerationNotActivated, os.ErrPermission
			}); !errors.Is(err, os.ErrPermission) {
				t.Fatal(err)
			}
			err = f.g.Collect(ctx, 2, func(context.Context, document.DocumentID, uint64) error {
				if where == "wait" {
					t.Fatal("удалено без Wait")
				}
				panic("секрет")
			})
			if !errors.Is(err, session.ErrGenerationUncertain) {
				t.Fatal(err)
			}
			code, trace := diagnostics.FromError(err)
			if code != "PanicFailure" || len(trace.Frames()) == 0 || strings.Contains(err.Error(), "секрет") {
				t.Fatal(code, err)
			}
			if err = f.g.Collect(ctx, 2, func(context.Context, document.DocumentID, uint64) error { t.Fatal("повторный GC"); return nil }); !errors.Is(err, session.ErrGenerationUncertain) {
				t.Fatal(err)
			}
		})
	}
}
