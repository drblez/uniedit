//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// Fault adapter моделирует подтверждённые/неизвестные исходы файлового owner.
// Реальные Unix/Windows syscalls проверяются дополнительно при T050/T051.
type saveFaultBackend struct {
	fail                   string
	injected               error
	original, temp, backup []byte
	stages                 []app.SaveStage
	steps                  []string
	publishes              int
	cancel                 context.CancelFunc
}

var errSaveInjectedFailure = errors.New("контролируемая ошибка storage")

func (b *saveFaultBackend) step(ctx context.Context, name string) error {
	b.steps = append(b.steps, name)
	if b.fail == "panic-"+name {
		panic(errSaveInjectedFailure)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.fail == name {
		if b.injected != nil {
			return b.injected
		}
		return errSaveInjectedFailure
	}
	return nil
}
func (b *saveFaultBackend) CreateTemp(ctx context.Context) (app.SaveTemp, error) {
	if err := b.step(ctx, "create"); err != nil {
		return nil, err
	}
	return b, nil
}
func (b *saveFaultBackend) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := b.step(ctx, "write"); err != nil {
		return 0, err
	}
	if offset != int64(len(b.temp)) {
		return 0, io.ErrShortWrite
	}
	if b.fail == "short-write" {
		return len(data) - 1, nil
	}
	b.temp = append(b.temp, data...)
	return len(data), nil
}
func (b *saveFaultBackend) Sync(ctx context.Context) error  { return b.step(ctx, "temp-sync") }
func (b *saveFaultBackend) Close(ctx context.Context) error { return b.step(ctx, "temp-close") }
func (b *saveFaultBackend) RecordStage(ctx context.Context, stage app.SaveStage) error {
	if err := b.step(ctx, "manifest-"+string(stage)); err != nil {
		return err
	}
	b.stages = append(b.stages, stage)
	return nil
}
func (b *saveFaultBackend) CheckDestination(ctx context.Context, options app.SaveOptions) error {
	if err := b.step(ctx, "version"); err != nil {
		return err
	}
	if b.fail == "conflict" {
		b.original = []byte("external")
		return app.ErrSaveConflict
	}
	return nil
}
func (b *saveFaultBackend) ArmPublication(ctx context.Context, options app.SaveOptions) error {
	if err := b.step(ctx, "arm"); err != nil {
		return err
	}
	if options.Existing {
		b.backup = bytes.Clone(b.original)
	}
	return nil
}
func (b *saveFaultBackend) Publish(ctx context.Context, options app.SaveOptions) (app.SavePublication, error) {
	b.publishes++
	if err := b.step(ctx, "publish"); err != nil {
		return app.SavePublicationUnknown, err
	}
	if b.fail == "no-clobber" {
		b.original = []byte("external-new")
		return app.SaveNotPublished, app.ErrSaveConflict
	}
	if b.fail == "acl-partial" {
		b.backup = bytes.Clone(b.original)
		b.original = nil
		return app.SavePublicationUnknown, errSaveInjectedFailure
	}
	if b.fail == "known-no-publish" {
		return app.SaveNotPublished, errSaveInjectedFailure
	}
	b.original = bytes.Clone(b.temp)
	if b.cancel != nil {
		b.cancel()
	}
	return app.SavePublished, nil
}
func (b *saveFaultBackend) VerifyPublished(ctx context.Context) error {
	return b.step(ctx, "verify-published")
}
func (b *saveFaultBackend) SyncPublication(ctx context.Context) error {
	return b.step(ctx, "directory-sync")
}

func saveTestImage() app.SaveImage {
	return app.SaveImage{Snapshot: document.DocumentSnapshot{ID: 1, RootID: 7, HistoryID: 1, Revision: 3, Mode: document.EditWindowed, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.Protected}, Stream: func(ctx context.Context, emit func([]byte) error) error {
		for _, text := range []string{"before-window\r\n", "window\n", "after-window\r"} {
			if err := emit([]byte(text)); err != nil {
				return err
			}
		}
		return nil
	}}
}
func saveTestOptions() app.SaveOptions {
	return app.SaveOptions{Existing: true, Expected: source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 9}, Size: 4, HasFullHash: true, FullHash: sha256.Sum256([]byte("disk"))}}
}

func TestSaveProtocolFaultsKeepOriginalAndWholeBuffer(t *testing.T) {
	for _, test := range []struct {
		fault     string
		outcome   app.SaveOutcome
		published bool
	}{
		{"create", app.SaveFailedBeforePublish, false}, {"write", app.SaveFailedBeforePublish, false}, {"short-write", app.SaveFailedBeforePublish, false},
		{"temp-sync", app.SaveFailedBeforePublish, false}, {"temp-close", app.SaveFailedBeforePublish, false},
		{"manifest-Prepared", app.SaveFailedBeforePublish, false}, {"version", app.SaveFailedBeforePublish, false}, {"conflict", app.SaveConflict, false},
		{"manifest-VersionChecked", app.SaveFailedBeforePublish, false}, {"arm", app.SaveFailedBeforePublish, false},
		{"known-no-publish", app.SaveFailedBeforePublish, false}, {"publish", app.SaveNeedsRecovery, false}, {"acl-partial", app.SaveNeedsRecovery, true},
		{"manifest-Published", app.SaveDurabilityUncertain, true}, {"verify-published", app.SaveNeedsRecovery, true},
		{"directory-sync", app.SaveDurabilityUncertain, true}, {"manifest-Durable", app.SaveDurabilityUncertain, true},
		{"panic-write", app.SaveFailedBeforePublish, false}, {"panic-publish", app.SaveNeedsRecovery, false},
	} {
		t.Run(test.fault, func(t *testing.T) {
			backend := &saveFaultBackend{fail: test.fault, original: []byte("disk")}
			image := saveTestImage()
			result, err := app.RunSave(context.Background(), 42, image, saveTestOptions(), backend)
			if err == nil || result.Outcome != test.outcome {
				t.Fatal(result, err)
			}
			if backend.publishes > 1 {
				t.Fatal("слепой повтор публикации")
			}
			if !test.published && test.fault != "conflict" && string(backend.original) != "disk" {
				t.Fatal("оригинал изменён до публикации")
			}
			if test.published && string(backend.backup) != "disk" {
				t.Fatal("backup потерян")
			}
			var available bytes.Buffer
			if err = image.Stream(context.Background(), func(data []byte) error { _, err := available.Write(data); return err }); err != nil || available.String() != "before-window\r\nwindow\nafter-window\r" {
				t.Fatal("буфер недоступен", err)
			}
		})
	}
}

func TestSaveProtocolNoClobberCancelAndDurableRevision(t *testing.T) {
	image := saveTestImage()
	backend := &saveFaultBackend{original: []byte("disk")}
	result, err := app.RunSave(context.Background(), 43, image, saveTestOptions(), backend)
	if err != nil || result.Outcome != app.SaveSucceeded || result.Stage != app.SaveDurable || result.Snapshot != image.Snapshot || string(backend.original) != "before-window\r\nwindow\nafter-window\r" {
		t.Fatal(result, err)
	}
	wantSteps := []string{"create", "write", "write", "write", "temp-sync", "temp-close", "manifest-Prepared", "version", "manifest-VersionChecked", "arm", "publish", "manifest-Published", "verify-published", "directory-sync", "manifest-Durable"}
	if !slices.Equal(backend.steps, wantSteps) || !slices.Equal(backend.stages, []app.SaveStage{app.SavePrepared, app.SaveVersionChecked, app.SavePublishedStage, app.SaveDurable}) {
		t.Fatal("нарушен порядок долговечности", backend.steps, backend.stages)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := &saveFaultBackend{original: []byte("disk")}
	result, err = app.RunSave(ctx, 44, image, saveTestOptions(), before)
	if !errors.Is(err, context.Canceled) || result.Outcome != app.SaveCancelledBeforePublish || before.publishes != 0 {
		t.Fatal(result, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	after := &saveFaultBackend{original: []byte("disk"), cancel: cancel}
	result, err = app.RunSave(ctx, 45, image, saveTestOptions(), after)
	if err == nil || result.Outcome != app.SaveDurabilityUncertain || after.publishes != 1 || string(after.backup) != "disk" {
		t.Fatal(result, err)
	}
	newTarget := &saveFaultBackend{fail: "no-clobber"}
	result, err = app.RunSave(context.Background(), 46, image, app.SaveOptions{}, newTarget)
	if !errors.Is(err, app.ErrSaveConflict) || result.Outcome != app.SaveConflict || string(newTarget.original) != "external-new" {
		t.Fatal(result, err)
	}
}

func TestSaveProtocolDiskSpacePermissionsAndLatchedWriteFailure(t *testing.T) {
	for _, cause := range []error{platform.ErrDiskSpace, os.ErrPermission, io.ErrClosedPipe} {
		backend := &saveFaultBackend{fail: "write", injected: cause, original: []byte("disk")}
		result, err := app.RunSave(context.Background(), 47, saveTestImage(), saveTestOptions(), backend)
		if !errors.Is(err, cause) || result.Outcome != app.SaveFailedBeforePublish || backend.publishes != 0 || string(backend.original) != "disk" {
			t.Fatal(result, err)
		}
	}
	backend := &saveFaultBackend{fail: "short-write", original: []byte("disk")}
	image := saveTestImage()
	image.Stream = func(_ context.Context, emit func([]byte) error) error {
		_ = emit([]byte("first"))
		_ = emit([]byte("second"))
		return nil
	}
	result, err := app.RunSave(context.Background(), 48, image, saveTestOptions(), backend)
	if !errors.Is(err, io.ErrShortWrite) || result.Outcome != app.SaveFailedBeforePublish || backend.publishes != 0 {
		t.Fatal("проигнорированная ошибка producer дала Saved", result, err)
	}
}
