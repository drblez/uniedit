//go:build windows

package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
)

// windowsSaveGate учитывает native handles и моделирует отказы до/после syscall.
// Нативные тесты выполняются на Windows CI, на Linux доступны cross-build/модели.
type windowsSaveGate struct {
	next          uint64
	live          map[uint64]bool
	before, after CallKind
	publications  int
}

var errWindowsSaveInjected = errors.New("контролируемый отказ I/O")

func (g *windowsSaveGate) AcquireFile(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	g.next++
	if g.live == nil {
		g.live = map[uint64]bool{}
	}
	g.live[g.next] = true
	return g.next, nil
}
func (g *windowsSaveGate) ReleaseFile(id uint64) { delete(g.live, id) }
func (g *windowsSaveGate) Do(ctx context.Context, call IOCall, action func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if call.Kind == g.before {
		return errWindowsSaveInjected
	}
	if call.Publishing {
		g.publications++
	}
	err := action()
	if err == nil && call.Kind == g.after {
		return errWindowsSaveInjected
	}
	return err
}

type windowsSaveRecorder struct{ records []SaveEvidence }

func (r *windowsSaveRecorder) RecordSave(ctx context.Context, e SaveEvidence) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.records = append(r.records, e)
	return nil
}
func windowsTestSave(t *testing.T, path string, id uint64, gate *windowsSaveGate) (*WindowsSaveBackend, *windowsSaveRecorder) {
	t.Helper()
	recorder := &windowsSaveRecorder{}
	b, err := OpenWindowsSave(context.Background(), gate, path, id, recorder)
	if b != nil {
		t.Cleanup(func() {
			if err := b.Close(context.Background()); err != nil {
				t.Error(err)
			}
			if len(gate.live) != 0 {
				t.Error("утечка native handles", len(gate.live))
			}
		})
	}
	if errors.Is(err, ErrSaveAsRequired) {
		t.Skip("нативный save profile требует локальный NTFS")
	}
	if err != nil {
		t.Fatal(err)
	}
	return b, recorder
}
func windowsExpected(t *testing.T, gate *windowsSaveGate, path string, raw []byte) source.SourceVersion {
	t.Helper()
	file, err := OpenLocalSource(context.Background(), gate, path)
	if err != nil {
		t.Fatal(err)
	}
	meta := file.Metadata()
	if err = file.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return source.SourceVersion{Generation: 1, Identity: meta.Identity, Size: meta.Size, Modified: meta.Modified, HasFullHash: true, FullHash: sha256.Sum256(raw)}
}
func prepareWindowsSave(t *testing.T, b *WindowsSaveBackend, options SaveOptions, raw []byte) {
	t.Helper()
	ctx := context.Background()
	temp, err := b.CreateTemp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := temp.WriteAt(ctx, raw, 0); err != nil || n != len(raw) {
		t.Fatal(n, err)
	}
	if err = temp.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = temp.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SavePrepared); err != nil {
		t.Fatal(err)
	}
	if err = b.CheckDestination(ctx, options); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SaveVersionChecked); err != nil {
		t.Fatal(err)
	}
	if err = b.ArmPublication(ctx, options); err != nil {
		t.Fatal(err)
	}
}
func TestWindowsSaveRealReplacementKeepsDACLAndIndependentBackup(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	path := filepath.Join(base, "документ.txt")
	original, newText := []byte("старая версия\r\n"), []byte("новая🙂\r\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	originalOwner := windowsTestOwner(t, path)
	originalDACL := windowsTestDACL(t, path)
	gate := &windowsSaveGate{}
	expected := windowsExpected(t, gate, path, original)
	b, recorder := windowsTestSave(t, path, 1, gate)
	options := SaveOptions{Existing: true, Expected: expected}
	prepareWindowsSave(t, b, options, newText)
	if len(recorder.records) == 0 || !recorder.records[len(recorder.records)-1].Armed || b.evidence.ReplacementBackup == "" {
		t.Fatal("нет durable participants")
	}
	publication, err := b.Publish(ctx, options)
	if err != nil || publication != SavePublished {
		t.Fatal(publication, err)
	}
	if err = b.RecordStage(ctx, SavePublishedStage); err != nil {
		t.Fatal(err)
	}
	if err = b.VerifyPublished(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.SyncPublication(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SaveDurable); err != nil {
		t.Fatal(err)
	}
	if !windowsTestOwner(t, path).Equals(originalOwner) {
		t.Fatal("владелец исходного файла изменён при сохранении")
	}
	if windowsTestDACL(t, path) != originalDACL {
		t.Fatal("права доступа исходного файла изменены при сохранении")
	}
	for name, want := range map[string][]byte{path: newText, filepath.Join(base, b.evidence.Backup): original, filepath.Join(base, b.evidence.ReplacementBackup): original} {
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("неверный участник", err)
		}
	}
	if _, err = b.Publish(ctx, options); err == nil || gate.publications != 1 {
		t.Fatal("повторная публикация", err)
	}
}

// Именованные потоки (ADS) у исходного, временного и опубликованного файла не
// мешают сохранению; ReplaceFileW переносит потоки замещаемого файла, которых
// нет у замещающего.
func TestWindowsSaveIgnoresAlternateDataStreams(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	path := filepath.Join(base, "потоки.txt")
	original, newText := []byte("старая версия\r\n"), []byte("новая версия\r\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+":uniedit-original", []byte("поток исходного"), 0600); err != nil {
		t.Fatal(err)
	}
	originalOwner := windowsTestOwner(t, path)
	gate := &windowsSaveGate{}
	expected := windowsExpected(t, gate, path, original)
	b, _ := windowsTestSave(t, path, 11, gate)
	options := SaveOptions{Existing: true, Expected: expected}
	prepareWindowsSave(t, b, options, newText)
	if err := os.WriteFile(filepath.Join(base, b.evidence.Temp)+":uniedit-temp", []byte("поток временного"), 0600); err != nil {
		t.Fatal(err)
	}
	publication, err := b.Publish(ctx, options)
	if err != nil || publication != SavePublished {
		t.Fatal(publication, err)
	}
	if err = b.RecordStage(ctx, SavePublishedStage); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path+":uniedit-published", []byte("поток опубликованного"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = b.VerifyPublished(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.SyncPublication(ctx); err != nil {
		t.Fatal(err)
	}
	if !windowsTestOwner(t, path).Equals(originalOwner) {
		t.Fatal("владелец файла с ADS изменён при сохранении")
	}
	for name, want := range map[string][]byte{path: newText, path + ":uniedit-original": []byte("поток исходного")} {
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("неверный поток", name, err)
		}
	}
}
func TestWindowsSaveWithAlternateDataStreamRejectsChangedContent(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "original.txt")
	raw := []byte("не менять")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+":uniedit-extra", []byte("поток"), 0600); err != nil {
		t.Fatal(err)
	}
	gate := &windowsSaveGate{}
	expected := windowsExpected(t, gate, path, raw)
	if err := os.WriteFile(path, []byte("изменено!"), 0600); err != nil {
		t.Fatal(err)
	}
	b, _ := windowsTestSave(t, path, 12, gate)
	ctx := context.Background()
	temp, err := b.CreateTemp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = temp.WriteAt(ctx, []byte("candidate"), 0); err != nil {
		t.Fatal(err)
	}
	if err = temp.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = temp.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SavePrepared); err != nil {
		t.Fatal(err)
	}
	if err = b.CheckDestination(ctx, SaveOptions{Existing: true, Expected: expected}); !errors.Is(err, ErrSaveConflict) {
		t.Fatal(err)
	}
	if gate.publications != 0 {
		t.Fatal("изменённый файл был опубликован")
	}
}
func TestWindowsSaveRealNoClobberAndPublicationFaults(t *testing.T) {
	for _, scenario := range []string{"new", "conflict", "denied", "lost-answer", "temp-changed", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			base := t.TempDir()
			path := filepath.Join(base, "new.txt")
			gate := &windowsSaveGate{}
			b, _ := windowsTestSave(t, path, 7, gate)
			options := SaveOptions{}
			raw := []byte("подготовленный текст")
			prepareWindowsSave(t, b, options, raw)
			switch scenario {
			case "conflict":
				if err := os.WriteFile(path, []byte("чужой файл"), 0600); err != nil {
					t.Fatal(err)
				}
			case "denied":
				gate.before = RenameCall
			case "lost-answer":
				gate.after = RenameCall
			case "temp-changed":
				if err := os.WriteFile(filepath.Join(base, b.evidence.Temp), []byte("изменён"), 0600); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			publication, err := b.Publish(ctx, options)
			switch scenario {
			case "new":
				if err != nil || publication != SavePublished {
					t.Fatal(publication, err)
				}
				if err = b.VerifyPublished(ctx); err != nil {
					t.Fatal(err)
				}
			case "lost-answer":
				if !errors.Is(err, errWindowsSaveInjected) || publication != SavePublished {
					t.Fatal(publication, err)
				}
			case "conflict":
				if !errors.Is(err, ErrSaveConflict) || publication != SaveNotPublished {
					t.Fatal(publication, err)
				}
			default:
				if err == nil || publication != SaveNotPublished {
					t.Fatal(publication, err)
				}
			}
			gate.before = ""
			gate.after = ""
		})
	}
}
func TestWindowsSaveRejectsHardlinksBeforePublication(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "original.txt")
	raw := []byte("не менять")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	gate := &windowsSaveGate{}
	expected := windowsExpected(t, gate, path, raw)
	b, _ := windowsTestSave(t, path, 9, gate)
	if err := os.Link(path, filepath.Join(base, "link.txt")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	temp, err := b.CreateTemp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = temp.WriteAt(ctx, []byte("candidate"), 0); err != nil {
		t.Fatal(err)
	}
	if err = temp.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = temp.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SavePrepared); err != nil {
		t.Fatal(err)
	}
	if err = b.CheckDestination(ctx, SaveOptions{Existing: true, Expected: expected}); !errors.Is(err, ErrSaveAsRequired) {
		t.Fatal(err)
	}
	if gate.publications != 0 {
		t.Fatal("hardlink был опубликован")
	}
	if b.evidence.TempIdentity.System != "Windows" || b.evidence.TempIdentity.VolumeID == 0 {
		t.Fatal(windows.ERROR_INVALID_DATA)
	}
}
