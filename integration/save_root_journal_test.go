//go:build integration && (linux || darwin)

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestSaveFrozenRootUsesDurableWorkerJournalAndKeepsConcurrentChanges(t *testing.T) {
	for _, scenario := range []string{"saved-after-edit-and-close", "armed-journal-failed", "binding-changed", "remote-worker-save"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ctx = worker.WithOperationID(ctx, 99)
			dir, path, gate, expected := localSaveFixture(t)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				pool.Stop()
				wait, stop := context.WithTimeout(context.Background(), 3*time.Second)
				defer stop()
				if err := pool.Wait(wait); err != nil {
					t.Error(err)
				}
			})
			directory, err := pool.OpenStateRoot(ctx, filepath.Join(dir, "journal"), []worker.ResourceKey{{Generation: 1}})
			if err != nil {
				t.Fatal(err)
			}
			name := platform.ObjectName{Kind: platform.SaveObject, ID: 99, Generation: 1}
			var log *worker.RemoteFile
			if scenario != "remote-worker-save" {
				log, err = directory.OpenObject(ctx, name, platform.CreateNew)
				if err != nil {
					t.Fatal(err)
				}
			}
			pages, err := document.OpenPageStore(ctx, newEditorPages(t), 16<<10)
			if err != nil {
				t.Fatal(err)
			}
			catalogue, err := document.CreateStoreCatalogue(ctx, pages, 7)
			if err != nil {
				t.Fatal(err)
			}
			raw := map[uint64]*actionPageBackend{}
			store := func(id uint64, kind document.PieceKind, text []byte) document.Piece {
				t.Helper()
				file := newEditorPages(t)
				raw[id] = file
				builder, err := document.NewStoreBuilder(ctx, pages, file, id, 1, kind, document.UTF8)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = builder.Append(ctx, text); err != nil {
					t.Fatal(err)
				}
				sealed, err := builder.Seal(ctx)
				if err != nil {
					t.Fatal(err)
				}
				catalogue, err = catalogue.Put(ctx, sealed.Descriptor().Seal)
				if err != nil {
					t.Fatal(err)
				}
				piece, err := sealed.Piece(0, uint64(len(text)), document.Count{}, document.Count{})
				if err != nil {
					t.Fatal(err)
				}
				return piece
			}
			stream := func(piece document.Piece) document.PieceStream {
				return document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }}
			}
			format := document.Format{Encoding: document.UTF8, InsertionEOL: document.CRLF}
			root, err := document.CreateRoot(ctx, pages, 1, format, stream(store(1, document.BasePiece, original)))
			if err != nil {
				t.Fatal(err)
			}
			history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := document.NewDocument(document.DocumentOptions{ID: 7, RootID: root.ID(), HistoryID: 1, SourceID: 9, Mode: document.EditWindowed, Format: format, Recovery: document.Protected})
			if err != nil {
				t.Fatal(err)
			}
			edit := func(id uint64, text []byte) error {
				provenance, err := document.NewProvenance(root)
				if err != nil {
					return err
				}
				span, err := provenance.WholeRange(ctx)
				if err != nil {
					return err
				}
				tx, err := document.PrepareTransaction(ctx, doc, root, span, stream(store(id, document.AddPiece, text)), format, nil)
				if err != nil {
					return err
				}
				if err = tx.Commit(ctx, doc, history, id); err != nil {
					return err
				}
				root = tx.Root()
				return nil
			}
			savedText := []byte("новый🙂\r\nmixed\n")
			if err = edit(2, savedText); err != nil {
				t.Fatal(err)
			}
			retention := &rootRetention{}
			frozen, err := document.FreezeRoot(ctx, doc, root, history, retention)
			if err != nil {
				t.Fatal(err)
			}
			savedState := doc.Snapshot()
			refs := frozen.References()
			options := platform.SaveOptions{Existing: true, Expected: expected}
			binding := session.SaveBinding{Document: savedState, Root: refs.Root, History: refs.History, Catalogue: catalogue.Reference(), RecoveryGeneration: 1, Options: options}
			injected := errors.New("отказ перед Armed")
			var backend platform.NativeSave
			if scenario == "remote-worker-save" {
				backend, err = directory.BeginSave(ctx, path, name, binding)
				if err == nil {
					err = edit(3, []byte("поздняя правка\n"))
				}
			} else {
				var journal *session.SaveJournal
				journal, err = session.CreateSaveJournal(ctx, log, 99, binding, directory.Sync)
				if err == nil {
					recorder := saveRecorder(func(ctx context.Context, e platform.SaveEvidence) error {
						if scenario == "armed-journal-failed" && e.Armed && e.Stage == platform.SaveVersionChecked {
							return injected
						}
						return journal.RecordSave(ctx, e)
					})
					backend, err = platform.OpenUnixSave(ctx, gate, path, 99, recorder)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			closed := make(chan error, 1)
			closingStarted := false
			if scenario == "saved-after-edit-and-close" {
				gate.hook = func(call platform.IOCall, action func() error) error {
					if call.Kind == platform.OpenCall && !closingStarted {
						closingStarted = true
						if err := edit(3, []byte("поздняя правка\n")); err != nil {
							return err
						}
						started := make(chan struct{})
						go func() { close(started); closed <- frozen.Close() }()
						<-started
						runtime.Gosched()
						select {
						case <-closed:
							return errors.New("pin отпущен до Save")
						default:
						}
					}
					return action()
				}
			}
			if scenario == "binding-changed" {
				changed := false
				gate.hook = func(call platform.IOCall, action func() error) error {
					err := action()
					if err == nil && call.Publishing && !changed {
						changed = true
						if err = doc.BindSavedSource(9, 77, savedState); err != nil {
							return err
						}
						return edit(3, []byte("новая привязка dirty\n"))
					}
					return err
				}
			}
			resolver := session.CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: func(ctx context.Context, descriptor document.StoreDescriptor) (session.StoreFile, error) {
				file, err := os.Open(raw[descriptor.ID].file.Name())
				if err != nil {
					return nil, err
				}
				return recoveryStoreFile{&actionPageBackend{file: file}}, nil
			}}
			// Save As обязан назначить новую SourceID до снятия dirty. Отказ
			// происходит до CreateTemp; тот же backend ниже выполняет обычный Save.
			for _, invalidBinding := range []struct {
				options   platform.SaveOptions
				newSource uint64
			}{{platform.SaveOptions{}, 0}, {options, savedState.SourceID}} {
				_, err := app.SaveFrozenRoot(ctx, 99, doc, frozen, resolver, invalidBinding.options, backend, invalidBinding.newSource)
				if !errors.Is(err, app.ErrInvalid) {
					t.Fatal("неверная привязка Save As принята", err)
				}
			}
			type completion struct {
				result app.SaveResult
				err    error
			}
			done := make(chan completion, 1)
			go func() {
				result, err := app.SaveFrozenRoot(ctx, 99, doc, frozen, resolver, options, backend, 0)
				done <- completion{result, err}
			}()
			var complete completion
			select {
			case complete = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Save завис при concurrent Close")
			}
			if closingStarted {
				select {
				case err = <-closed:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("snapshot Close не завершён")
				}
			} else if err = frozen.Close(); err != nil {
				t.Fatal(err)
			}
			if retention.active != 0 {
				t.Fatal("pin не освобождён")
			}
			if err = backend.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if len(gate.active) != 0 {
				t.Fatal("дескрипторы Save не закрыты")
			}
			state := doc.Snapshot()
			if scenario == "remote-worker-save" {
				log, err = directory.OpenObject(ctx, name, platform.ReadOnly)
				if err != nil {
					t.Fatal(err)
				}
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			records, readErr := session.ReadSaveJournal(ctx, log, nil)
			if readErr != nil {
				t.Fatal(readErr)
			}
			switch scenario {
			case "saved-after-edit-and-close", "remote-worker-save":
				if complete.err != nil || complete.result.Outcome != app.SaveSucceeded || !complete.result.ModelUpdated || !state.Dirty || state.Revision != 3 || state.SaveRevision != 2 || !bytes.Equal(contents, savedText) || records.Records != 5 || records.Last.Stage != platform.SaveDurable {
					t.Fatal(complete, state, records)
				}
			case "binding-changed":
				if !errors.Is(complete.err, document.ErrStale) || complete.result.Outcome != app.SaveSucceeded || complete.result.ModelUpdated || state.SourceID != 77 || !state.Dirty || !bytes.Equal(contents, savedText) || records.Last.Stage != platform.SaveDurable {
					t.Fatal(complete, state, records)
				}
			case "armed-journal-failed":
				if !errors.Is(complete.err, injected) || complete.result.Outcome != app.SaveFailedBeforePublish || !state.Dirty || !bytes.Equal(contents, original) || records.Records != 2 || records.Last.Armed {
					t.Fatal(complete, state, records)
				}
			}
			if records.Binding.Root != refs.Root || records.Binding.History != refs.History || records.Binding.Document != savedState {
				t.Fatal("journal следовал за новой моделью")
			}
			if err = log.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err = directory.Close(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
