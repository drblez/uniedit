//go:build integration && (linux || darwin)

package integration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// Проверяет реальный RPC и durable journal; roots здесь фиксированные DTO
// transport fixture. Реальный pinned root проверяет save_root_journal_test.go.
func TestSaveWorkerPublishesOnlyInStateAndRetainsManifest(t *testing.T) {
	for _, scenario := range []string{"existing", "new", "conflict", "no-clobber"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ctx = worker.WithOperationID(ctx, 901)
			dir, path, _, expected := localSaveFixture(t)
			old, err := os.ReadFile(path)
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
			state, err := pool.OpenStateRoot(ctx, filepath.Join(dir, "save-rpc"), []worker.ResourceKey{{Generation: 1}})
			if err != nil {
				t.Fatal(err)
			}
			doc, err := document.NewDocument(document.DocumentOptions{ID: 7, RootID: 1, HistoryID: 1, SourceID: 9, Mode: document.EditFull, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Recovery: document.Protected})
			if err != nil {
				t.Fatal(err)
			}
			options := platform.SaveOptions{Existing: true, Expected: expected}
			if scenario == "new" || scenario == "no-clobber" {
				options = platform.SaveOptions{}
				if scenario == "new" {
					path = filepath.Join(dir, "новый🙂.txt")
				}
			}
			if scenario == "conflict" {
				options.Expected.Modified.Seconds++
			}
			binding := session.SaveBinding{Document: doc.Snapshot(), Root: recoveryRef(1), History: recoveryRef(2), Catalogue: recoveryRef(3), RecoveryGeneration: 1, Options: options}
			if !options.Existing {
				binding.NewSourceID = 10
			}
			name := platform.ObjectName{Kind: platform.SaveObject, ID: 901, Generation: 1}
			backend, err := state.BeginSave(ctx, path, name, binding)
			if err != nil {
				t.Fatal(err)
			}
			text := bytes.Repeat([]byte("весь root🙂\r\n"), 30000)
			result, err := app.RunSave(ctx, 901, app.SaveImage{Snapshot: doc.Snapshot(), Stream: func(ctx context.Context, emit func([]byte) error) error {
				for offset := 0; offset < len(text); {
					end := min(offset+64<<10, len(text))
					if err := emit(text[offset:end]); err != nil {
						return err
					}
					offset = end
				}
				return nil
			}}, options, delayedSaveStep{backend})
			if scenario == "conflict" || scenario == "no-clobber" {
				if result.Outcome != app.SaveConflict || !errors.Is(err, platform.ErrSaveConflict) {
					t.Fatal(result, err)
				}
			} else if err != nil || result.Outcome != app.SaveSucceeded {
				for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(cause) {
					t.Logf("Save cause: %T: %v", cause, cause)
				}
				t.Fatal(result, err)
			}
			if err = backend.Close(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want := text
			if scenario == "conflict" || scenario == "no-clobber" {
				want = old
			}
			if !bytes.Equal(got, want) {
				t.Fatal("содержимое назначения не соответствует исходу")
			}
			file, err := state.OpenObject(ctx, name, platform.ReadOnly)
			if err != nil {
				t.Fatal(err)
			}
			journal, err := session.ReadSaveJournal(ctx, file, nil)
			if err != nil || journal.Binding != binding || journal.Records == 0 {
				t.Fatal(journal, err)
			}
			if scenario == "existing" || scenario == "new" {
				if journal.Records != 5 || journal.Last.Stage != platform.SaveDurable {
					t.Fatal(journal)
				}
			}
			if err = file.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err = state.Close(ctx); err != nil {
				t.Fatal(err)
			}
			// Даже raw IPC другой роли не может создать Save capability.
			for _, role := range []worker.Role{worker.BulkRole, worker.ViewportRole} {
				ticket, err := pool.Submit(ctx, role, []worker.ResourceKey{{Generation: 1}}, worker.Frame{Header: worker.Header{Kind: worker.StartMessage, OperationID: 901, Command: worker.SaveOpenCommand}, Payload: []byte("{}")})
				if err != nil {
					t.Fatal(err)
				}
				answer := <-ticket.Future.Result()
				var remote *worker.RemoteError
				if !errors.As(answer.Err, &remote) || remote.Code != "AccessDenied" {
					t.Fatal(answer.Err)
				}
			}
		})
	}
}

// delayedSaveStep принудительно оставляет промежуток для supervisor tick после
// ArmPublication, когда публикация ещё не запущена, а capability принадлежит owner.
type delayedSaveStep struct{ app.SaveBackend }

// ArmPublication сохраняет настоящий протокол, затем моделирует паузу GUI/caller.
func (s delayedSaveStep) ArmPublication(ctx context.Context, options app.SaveOptions) error {
	if err := s.SaveBackend.ArmPublication(ctx, options); err != nil {
		return err
	}
	time.Sleep(50 * time.Millisecond)
	return nil
}
