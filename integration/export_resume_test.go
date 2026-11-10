//go:build integration && linux

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// exportFault описывает единственную воспроизводимую границу отказа файловой пробы.
type exportFault struct {
	stage   string
	ordinal int
	after   bool
}

// exportTestIO — Linux contract adapter с реальными файлами, atomic manifest и
// no-clobber link. Это тестовый controlled I/O, а не поставочная реализация worker.
type exportTestIO struct {
	base, temp, dest, manifest, pin, selection string
	file                                       *os.File
	fault                                      exportFault
	counts                                     map[string]int
	events                                     []exportFault
	clock                                      time.Time
	synced                                     uint64
	quiescent                                  bool
	onWrite                                    func()
}

// exportInjected отличает управляемый сбой от отказа проверяемого алгоритма.
var exportInjected = errors.New("управляемый сбой export I/O")

// testFileIdentity получает настоящие dev/inode без разыменования ссылок.
func testFileIdentity(path string) (source.FileIdentity, uint64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return source.FileIdentity{}, 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return source.FileIdentity{}, 0, result.ErrExportRecovery
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Size() < 0 {
		return source.FileIdentity{}, 0, result.ErrExportRecovery
	}
	return source.FileIdentity{System: "Linux", VolumeID: uint64(stat.Dev), FileLow: stat.Ino}, uint64(info.Size()), nil
}

// newExportTestIO создаёт только свои файлы в изолированном временном каталоге.
func newExportTestIO(t *testing.T, selection []uint64) *exportTestIO {
	t.Helper()
	base := t.TempDir()
	b := &exportTestIO{base: base, temp: filepath.Join(base, "export.tmp"), dest: filepath.Join(base, "export.txt"), manifest: filepath.Join(base, "checkpoint"), pin: filepath.Join(base, "pin"), selection: filepath.Join(base, "selection"), counts: make(map[string]int), clock: time.Unix(100, 0), quiescent: true}
	file, err := os.OpenFile(b.temp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	b.file = file
	data := make([]byte, 0, len(selection)*8)
	for _, id := range selection {
		data = binary.LittleEndian.AppendUint64(data, id)
	}
	if err = os.WriteFile(b.selection, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b.file != nil {
			_ = b.file.Close()
			b.file = nil
		}
	})
	return b
}

// before регистрирует каждую интересующую границу и при необходимости отказывает.
func (b *exportTestIO) before(ctx context.Context, stage string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.counts[stage]++
	b.events = append(b.events, exportFault{stage: stage, ordinal: b.counts[stage]})
	if b.fault.stage == stage && b.fault.ordinal == b.counts[stage] && !b.fault.after {
		return exportInjected
	}
	return nil
}

// after внедряет сбой после установленного эффекта, до подтверждения caller.
func (b *exportTestIO) after(stage string) error {
	if b.fault.stage == stage && b.fault.ordinal == b.counts[stage] && b.fault.after {
		return exportInjected
	}
	return nil
}

// opened переоткрывает собственный temp после подтверждённого закрытия прошлого owner.
func (b *exportTestIO) opened() (*os.File, error) {
	if b.file != nil {
		return b.file, nil
	}
	file, err := os.OpenFile(b.temp, os.O_RDWR, 0)
	if err == nil {
		b.file = file
	}
	return file, err
}

// Pin записывает отдельное удержание plan, переживающее закрытие панели/owner.
func (b *exportTestIO) Pin(ctx context.Context, plan result.ExportPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return os.WriteFile(b.pin, data, 0600)
}

// VerifyPins проверяет сохранённый план и immutable выбор после logical restart.
func (b *exportTestIO) VerifyPins(ctx context.Context, plan result.ExportPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(b.pin)
	if err != nil {
		return err
	}
	var pinned result.ExportPlan
	if json.Unmarshal(data, &pinned) != nil || pinned != plan || plan.Destination != b.dest {
		return result.ErrExportRecovery
	}
	if !plan.Selection.All {
		data, err := os.ReadFile(b.selection)
		if err != nil {
			return err
		}
		if len(data)%8 != 0 || uint64(len(data)/8) != plan.Selection.Rows || sha256.Sum256(data) != plan.Selection.SHA256 {
			return result.ErrExportRecovery
		}
		var previous uint64
		for i := 0; i < len(data); i += 8 {
			id := binary.LittleEndian.Uint64(data[i:])
			if id >= plan.Boundary.Rows || i > 0 && id <= previous {
				return result.ErrExportRecovery
			}
			previous = id
		}
	}
	return nil
}

// Objects возвращает текущие реальные identities и признак обследованного I/O.
func (b *exportTestIO) Objects(ctx context.Context) (result.ExportObjects, error) {
	if err := ctx.Err(); err != nil {
		return result.ExportObjects{}, err
	}
	directory, _, err := testFileIdentity(b.base)
	if err != nil {
		return result.ExportObjects{}, err
	}
	temp, size, err := testFileIdentity(b.temp)
	return result.ExportObjects{Directory: directory, Temp: temp, TempBytes: size, Quiescent: b.quiescent}, err
}

// ReadAt читает temp по нулевому offset после проверки ctx.
func (b *exportTestIO) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	file, err := b.opened()
	if err != nil {
		return 0, err
	}
	return file.ReadAt(data, offset)
}

// WriteAt отмечает время полезной работы и управляемый отказ до/после записи.
func (b *exportTestIO) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := b.before(ctx, "Write"); err != nil {
		return 0, err
	}
	file, err := b.opened()
	if err != nil {
		return 0, err
	}
	n, err := file.WriteAt(data, offset)
	b.clock = b.clock.Add(200 * time.Millisecond)
	if err == nil {
		err = b.after("Write")
	}
	if b.onWrite != nil {
		b.onWrite()
	}
	return n, err
}

// Truncate удаляет только собственный неподтверждённый хвост после проверки core.
func (b *exportTestIO) Truncate(ctx context.Context, length uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := b.opened()
	if err != nil {
		return err
	}
	return file.Truncate(int64(length))
}

// Sync подтверждает текущую длину, не публикуя checkpoint вместо flush.
func (b *exportTestIO) Sync(ctx context.Context) error {
	if err := b.before(ctx, "Sync"); err != nil {
		return err
	}
	file, err := b.opened()
	if err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	b.synced = uint64(info.Size())
	return b.after("Sync")
}

// CloseTemp подтверждает закрытие реального дескриптора до no-clobber публикации.
func (b *exportTestIO) CloseTemp(ctx context.Context) error {
	if err := b.before(ctx, "Close"); err != nil {
		return err
	}
	if b.file != nil {
		err := b.file.Close()
		b.file = nil
		if err != nil {
			return err
		}
	}
	return b.after("Close")
}

// syncTestDirectory подтверждает переименование manifest/link в тестовом каталоге.
func syncTestDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// SaveCheckpoint проверяет Sync-before-manifest и атомарно заменяет только свой manifest.
func (b *exportTestIO) SaveCheckpoint(ctx context.Context, data []byte) error {
	if err := b.before(ctx, "Checkpoint"); err != nil {
		return err
	}
	checkpoint, err := result.DecodeExportCheckpoint(data)
	if err != nil || checkpoint.ConfirmedOutputBytes > b.synced {
		return errors.Join(err, errors.New("checkpoint до Sync temp"))
	}
	file, err := os.OpenFile(b.manifest+".next", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if err = errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = os.Rename(b.manifest+".next", b.manifest); err != nil {
		return err
	}
	if err = syncTestDirectory(b.base); err != nil {
		return err
	}
	return b.after("Checkpoint")
}

// LoadCheckpoint читает реально опубликованный manifest после logical restart.
func (b *exportTestIO) LoadCheckpoint(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.ReadFile(b.manifest)
}

// SelectedRow читает один fixed-width ID из immutable выбора без массива в exporter.
func (b *exportTestIO) SelectedRow(ctx context.Context, _ result.ExportSelection, ordinal uint64) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	file, err := os.Open(b.selection)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	var data [8]byte
	if _, err = file.ReadAt(data[:], int64(ordinal*8)); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(data[:]), nil
}

// Publish выполняет один атомарный no-clobber link, оставляя свой temp для обследования.
func (b *exportTestIO) Publish(ctx context.Context, _ result.ExportCheckpoint) error {
	if err := b.before(ctx, "Publish"); err != nil {
		return err
	}
	if err := os.Link(b.temp, b.dest); err != nil {
		return err
	}
	return b.after("Publish")
}

// Published различает установленную собственную публикацию и доказанное её отсутствие.
func (b *exportTestIO) Published(ctx context.Context, c result.ExportCheckpoint) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !b.quiescent {
		return false, result.ErrExportRecovery
	}
	directory, _, err := testFileIdentity(b.base)
	if err != nil || directory != c.Directory {
		return false, result.ErrExportRecovery
	}
	identity, _, err := testFileIdentity(b.dest)
	path := b.dest
	published := true
	if errors.Is(err, os.ErrNotExist) {
		path, published = b.temp, false
		identity, _, err = testFileIdentity(path)
	}
	if err != nil || identity != c.Temp {
		return false, result.ErrExportRecovery
	}
	data, err := os.ReadFile(path)
	if err != nil || uint64(len(data)) != c.ConfirmedOutputBytes || sha256.Sum256(data) != c.PrefixSHA256 {
		return false, result.ErrExportRecovery
	}
	return published, nil
}

// SyncPublished подтверждает каталог после установленной no-clobber публикации.
func (b *exportTestIO) SyncPublished(ctx context.Context) error {
	if err := b.before(ctx, "PublishSync"); err != nil {
		return err
	}
	if err := syncTestDirectory(b.base); err != nil {
		return err
	}
	return b.after("PublishSync")
}

// ReleasePins идемпотентно освобождает собственный pin и лишнюю temp ссылку после успеха.
func (b *exportTestIO) ReleasePins(ctx context.Context, _ result.ExportPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Stat(b.dest); err == nil {
		data, err := b.LoadCheckpoint(ctx)
		if err != nil {
			return err
		}
		checkpoint, err := result.DecodeExportCheckpoint(data)
		if err != nil {
			return err
		}
		identity, _, inspectErr := testFileIdentity(b.temp)
		if inspectErr == nil && identity == checkpoint.Temp {
			if err = os.Remove(b.temp); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if err := os.Remove(b.pin); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DiscardOwn удаляет только файлы данной тестовой capability и закрывает её handle.
func (b *exportTestIO) DiscardOwn(ctx context.Context, _ result.ExportCheckpoint) error {
	if err := b.CloseTemp(ctx); err != nil {
		return err
	}
	// Journal/selection удерживаются до durable Discarded, как в production.
	for _, path := range []string{b.temp} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// TestExportDiscardIntentSurvivesEachCheckpointFault доказывает, что явное
// решение не теряется после unlink temp и повтор не возобновляет вывод.
func TestExportDiscardIntentSurvivesEachCheckpointFault(t *testing.T) {
	for _, ordinal := range []int{2, 3} {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("checkpoint-%d-after-%v", ordinal, after), func(t *testing.T) {
				store, b, plan, _ := exportFixture(t, true)
				e, err := result.StartExport(t.Context(), store, b, plan, nil)
				if err != nil {
					t.Fatal(err)
				}
				b.fault = exportFault{stage: "Checkpoint", ordinal: ordinal, after: after}
				if err = e.Discard(t.Context()); err == nil {
					t.Fatal("fault not reached")
				}
				b.resetOwner(t)
				e, err = result.ResumeExport(t.Context(), store, b, plan, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err = e.Discard(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err = os.Stat(b.temp); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("temp retained", err)
				}
				if _, err = os.Stat(b.pin); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("pin retained", err)
				}
				b.resetOwner(t)
				e, err = result.ResumeExport(t.Context(), store, b, plan, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err = e.Run(t.Context(), nil); err != nil {
					t.Fatal("repeat discard", err)
				}
				if _, err = os.Stat(b.dest); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("discard republished", err)
				}
			})
		}
	}
}

// resetOwner закрывает предыдущий handle и создаёт новое transient состояние;
// подтверждённый manifest/pin/selection остаются только на диске.
func (b *exportTestIO) resetOwner(t *testing.T) {
	t.Helper()
	if b.file != nil {
		if err := b.file.Close(); err != nil {
			t.Fatal(err)
		}
		b.file = nil
	}
	b.fault = exportFault{}
	b.counts = make(map[string]int)
	b.events = nil
	b.onWrite = nil
}

// exportFixture готовит immutable строки, полный/выбранный план и независимый
// ожидаемый вывод, включая длинную Unicode строку и пропуск средней записи.
func exportFixture(t *testing.T, selected bool) (*result.Store, *exportTestIO, result.ExportPlan, []byte) {
	t.Helper()
	backends, _ := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{strings.Repeat("я", 600000) + "END", "пропустить", "last ERROR"}
	rows := make([]result.ResultRow, len(texts))
	for i, text := range texts {
		rows[i] = resultRow(t, store, text, uint64(i+10))
	}
	if err = store.CommitBatch(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	selection := []uint64{0, 1, 2}
	if selected {
		selection = []uint64{0, 2}
	}
	b := newExportTestIO(t, selection)
	plan := result.ExportPlan{ExportID: 99, Store: resultIdentity(), Boundary: store.Boundary(), Completeness: result.Incomplete, Selection: result.ExportSelection{All: !selected, Rows: uint64(len(selection))}, Format: "text-v1", Encoding: document.UTF8, Destination: b.dest}
	if selected {
		data, err := os.ReadFile(b.selection)
		if err != nil {
			t.Fatal(err)
		}
		plan.Selection.ID, plan.Selection.Generation = 11, 1
		plan.Selection.SHA256 = sha256.Sum256(data)
	} else {
		plan.Selection.SHA256 = result.AllSelectionHash(plan.Boundary.Rows)
	}
	var expected bytes.Buffer
	expected.WriteString("# Неполный набор результатов\n")
	for _, id := range selection {
		expected.WriteString("3:" + strconv.FormatUint(id+10, 10) + "\t" + texts[id] + "\n")
	}
	return store, b, plan, expected.Bytes()
}

// TestExportResumeEveryWriteSyncManifestAndPublicationBoundary прерывает полный
// и выбранный экспорт до/после каждой границы, дважды возобновляет и сверяет bytes.
func TestExportResumeEveryWriteSyncManifestAndPublicationBoundary(t *testing.T) {
	for _, selected := range []bool{false, true} {
		store, baseline, plan, expected := exportFixture(t, selected)
		engine, err := result.StartExport(t.Context(), store, baseline, plan, func() time.Time { return baseline.clock })
		if err != nil {
			t.Fatal(err)
		}
		if err = engine.Run(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		events := append([]exportFault(nil), baseline.events...)
		for _, event := range events {
			if event.ordinal == 1 && (event.stage == "Sync" || event.stage == "Checkpoint") {
				// Создание проверяется отдельно; последующие точки должны возобновляться.
				continue
			}
			for _, after := range []bool{false, true} {
				t.Run(fmt.Sprintf("selected=%t/%s/%d/after=%t", selected, event.stage, event.ordinal, after), func(t *testing.T) {
					store, b, plan, want := exportFixture(t, selected)
					engine, err := result.StartExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
					if err != nil {
						t.Fatal(err)
					}
					b.fault = exportFault{stage: event.stage, ordinal: event.ordinal, after: after}
					if err = engine.Run(t.Context(), nil); !errors.Is(err, exportInjected) {
						t.Fatal("сбой не достигнут", event, err)
					}
					b.resetOwner(t)
					for restart := 0; restart < 2; restart++ {
						resumed, err := result.ResumeExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
						if err != nil {
							t.Fatal(restart, err)
						}
						if err = resumed.Run(t.Context(), nil); err != nil {
							t.Fatal(restart, err)
						}
					}
					got, err := os.ReadFile(b.dest)
					if err != nil || !bytes.Equal(got, want) || !bytes.Equal(got, expected) {
						t.Fatal("непрерывный и продолженный вывод отличаются", len(got), len(want), err)
					}
					if _, err = os.Stat(b.pin); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("pin не освобождён", err)
					}
				})
			}
		}
	}
}

// TestExportRejectsChangedTempSelectionGenerationAndUnconfirmedOwner запрещает
// дописывание и truncate подменённых/коротких данных или при неизвестном I/O исходе.
func TestExportRejectsChangedTempSelectionGenerationAndUnconfirmedOwner(t *testing.T) {
	for _, scenario := range []string{"prefix", "short", "identity", "selection", "generation", "owner"} {
		t.Run(scenario, func(t *testing.T) {
			store, b, plan, _ := exportFixture(t, true)
			engine, err := result.StartExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
			if err != nil {
				t.Fatal(err)
			}
			b.fault = exportFault{stage: "Write", ordinal: 6}
			if err = engine.Run(t.Context(), nil); !errors.Is(err, exportInjected) {
				t.Fatal(err)
			}
			b.resetOwner(t)
			err = nil
			switch scenario {
			case "prefix":
				file, _ := b.opened()
				_, err = file.WriteAt([]byte("X"), 0)
			case "short":
				file, _ := b.opened()
				err = file.Truncate(1)
			case "identity":
				err = os.Rename(b.temp, b.temp+".old")
				if err == nil {
					err = os.WriteFile(b.temp, []byte("foreign"), 0600)
				}
			case "selection":
				err = os.WriteFile(b.selection, []byte("changed"), 0600)
			case "generation":
				plan.Store.Generation++
			case "owner":
				b.quiescent = false
			}
			if err != nil {
				t.Fatal(err)
			}
			resumed, err := result.ResumeExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
			if err == nil {
				err = resumed.Run(t.Context(), nil)
			}
			if !errors.Is(err, result.ErrExportRecovery) || b.counts["Write"] != 0 {
				t.Fatal(scenario, b.counts, err)
			}
		})
	}
}

// TestExportCreationFaultsKeepPins проверяет первые Sync/manifest до появления
// resumable точки: pin не теряется, а пустой собственный temp допускает повтор подготовки.
func TestExportCreationFaultsKeepPins(t *testing.T) {
	for _, stage := range []string{"Sync", "Checkpoint"} {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/after=%t", stage, after), func(t *testing.T) {
				store, b, plan, expected := exportFixture(t, false)
				b.fault = exportFault{stage: stage, ordinal: 1, after: after}
				if _, err := result.StartExport(t.Context(), store, b, plan, nil); !errors.Is(err, exportInjected) {
					t.Fatal(err)
				}
				if _, err := os.Stat(b.pin); err != nil {
					t.Fatal("pin потерян до создания точки", err)
				}
				b.resetOwner(t)
				engine, err := result.ResumeExport(t.Context(), store, b, plan, nil)
				if errors.Is(err, os.ErrNotExist) {
					engine, err = result.StartExport(t.Context(), store, b, plan, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err = engine.Run(t.Context(), nil); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(b.dest)
				if err != nil || !bytes.Equal(data, expected) {
					t.Fatal(len(data), err)
				}
			})
		}
	}
}

// TestExportCancelDuringResumeValidationLeavesTail проверяет отмену O(prefix)
// проверки до truncate/дописывания и последующий успешный новый Resume owner.
func TestExportCancelDuringResumeValidationLeavesTail(t *testing.T) {
	store, b, plan, expected := exportFixture(t, false)
	engine, err := result.StartExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
	if err != nil {
		t.Fatal(err)
	}
	b.fault = exportFault{stage: "Write", ordinal: 6, after: true}
	if err = engine.Run(t.Context(), nil); !errors.Is(err, exportInjected) {
		t.Fatal(err)
	}
	b.resetOwner(t)
	before, err := os.ReadFile(b.temp)
	if err != nil {
		t.Fatal(err)
	}
	engine, err = result.ResumeExport(t.Context(), store, b, plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err = engine.Run(ctx, func(uint64, uint64) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(b.temp)
	if err != nil || !bytes.Equal(before, after) || b.counts["Write"] != 0 {
		t.Fatal("отмена проверки изменила temp", len(before), len(after), err)
	}
	b.resetOwner(t)
	engine, err = result.ResumeExport(t.Context(), store, b, plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = engine.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(b.dest)
	if err != nil || !bytes.Equal(got, expected) {
		t.Fatal(len(got), err)
	}
}

// TestExportCancelDiscardAndNoClobber сохраняет checkpoint/pin после Cancel,
// позволяет явный отказ и не затирает появившееся чужое назначение.
func TestExportCancelDiscardAndNoClobber(t *testing.T) {
	for _, discard := range []bool{false, true} {
		store, b, plan, expected := exportFixture(t, false)
		engine, err := result.StartExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		b.onWrite = func() {
			if b.counts["Write"] == 6 {
				cancel()
			}
		}
		if err = engine.Run(ctx, nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		cancel()
		if _, err = os.Stat(b.pin); err != nil {
			t.Fatal("Cancel потерял pin", err)
		}
		b.resetOwner(t)
		resumed, err := result.ResumeExport(t.Context(), store, b, plan, func() time.Time { return b.clock })
		if err != nil {
			t.Fatal(err)
		}
		if discard {
			if err = resumed.Discard(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(b.temp); !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			continue
		}
		if err = os.WriteFile(b.dest, []byte("foreign"), 0600); err != nil {
			t.Fatal(err)
		}
		if err = resumed.Run(t.Context(), nil); err == nil {
			t.Fatal("clobber принят")
		}
		data, _ := os.ReadFile(b.dest)
		if string(data) != "foreign" || bytes.Equal(data, expected) {
			t.Fatal("чужое назначение изменено")
		}
		b.resetOwner(t)
		resumed, err = result.ResumeExport(t.Context(), store, b, plan, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = resumed.Run(t.Context(), nil); !errors.Is(err, result.ErrExportRecovery) {
			t.Fatal(err)
		}
	}
}

// Компилятор проверяет полноту тестового адаптера отдельно от runtime сценариев.
var _ result.ExportIO = (*exportTestIO)(nil)
