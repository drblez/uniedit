//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestRootAndHistoryUseRealStateWorkerBackend(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 1)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "state")
	resources := []worker.ResourceKey{{Generation: 1}}
	directory, err := pool.OpenStateRoot(ctx, path, resources)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	data, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.BaseObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	builder, err := document.NewStoreBuilder(ctx, pages, data, 1, 1, document.BasePiece, document.UTF8)
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("base\r\n")
	if _, err = builder.Append(ctx, text); err != nil {
		t.Fatal(err)
	}
	store, err := builder.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	piece, err := store.Piece(0, uint64(len(text)), document.Count{}, document.Count{})
	if err != nil {
		t.Fatal(err)
	}
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }})
	if err != nil {
		t.Fatal(err)
	}
	history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: root.ID(), HistoryID: 1, Mode: document.EditFull, Format: root.Format(), Recovery: document.Protected})
	if err != nil {
		t.Fatal(err)
	}
	ctx = worker.WithOperationID(parent, 2)
	position := document.DocPosition{RootID: root.ID(), PieceID: 1, Offset: uint64(len(text))}
	tx, err := document.PrepareTransaction(ctx, doc, root, document.DocRange{Start: position, End: position}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }}, root.Format(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx, doc, history, 1); err != nil {
		t.Fatal(err)
	}
	if err = document.UndoDocument(ctx, doc, history, 2); err != nil || doc.Snapshot().RootID != root.ID() {
		t.Fatal("RPC undo", err)
	}
	fresh, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := document.LoadHistory(ctx, fresh, history.Reference())
	if err != nil || loaded.Snapshot() != history.Snapshot() {
		t.Fatal("история на диске не восстановлена", err)
	}
	viewportDir, err := pool.OpenRootForRole(ctx, worker.ViewportRole, path, resources)
	if err != nil {
		t.Fatal(err)
	}
	viewportFile, err := viewportDir.OpenObject(ctx, platform.ObjectName{Kind: platform.BaseObject, ID: 1, Generation: 1}, platform.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len(text))
	if _, err = viewportFile.ReadAt(ctx, buffer, 0); err != nil || string(buffer) != string(text) {
		t.Fatal("приоритетный reader", string(buffer), err)
	}
	for _, close := range []func(context.Context) error{viewportFile.Close, viewportDir.Close, data.Close, metadata.Close, directory.Close} {
		if err = close(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Только harness создаёт fixture. Код документа/контроллер обращается к ней
	// через настоящий отдельный viewport worker, включая Stat/права/identity.
	userPath := filepath.Join(base, "user; $(literal) я.txt")
	userText := []byte("user source\r\nя")
	if err = os.WriteFile(userPath, userText, 0644); err != nil {
		t.Fatal(err)
	}
	ctx = worker.WithOperationID(parent, 3)
	fileSource, err := source.OpenFileSource(ctx, worker.RemoteInspector{Pool: pool, Role: worker.ViewportRole, Resources: resources}, 1, userPath, source.OpenOptions{Generation: 1, ScopeRoot: base})
	if err != nil {
		t.Fatal(err)
	}
	if fileSource.Version.Size != uint64(len(userText)) || fileSource.Version.Identity.Validate() != nil {
		t.Fatal(fileSource)
	}
	rawSource, err := pool.OpenSource(ctx, worker.ViewportRole, userPath, resources)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := rawSource.SourceMetadata(ctx)
	if err != nil || observed.Identity != fileSource.Version.Identity {
		t.Fatal(observed, err)
	}
	buffer = make([]byte, len(userText))
	if _, err = rawSource.ReadAt(ctx, buffer, 0); err != nil || string(buffer) != string(userText) {
		t.Fatal(string(buffer), err)
	}
	if _, err = rawSource.WriteAt(ctx, []byte("lost"), 0); err == nil {
		t.Fatal("исходник получил write API")
	}
	if err = rawSource.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Настоящий новый процесс открывает подтверждённую голову, не повторяя правку.
	if err = pool.StopWorker(4, 1); err != nil {
		t.Fatal(err)
	}
	if err = pool.WaitWorker(ctx, 4, 1); err != nil {
		t.Fatal(err)
	}
	if err = pool.RestartSlot(4, 1, executable, worker.DefaultIOPolicy()); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.SubmitTo(ctx, 4, 1, resources, worker.Frame{Header: worker.Header{Kind: worker.StartMessage, OperationID: 4, Command: string(platform.SizeCommand), Handle: 1}}); !errors.Is(err, worker.ErrStaleReply) {
		t.Fatal("старый handle адресует новый процесс", err)
	}
	if err = pool.ConfirmInspection(4, 1); !errors.Is(err, worker.ErrStaleReply) {
		t.Fatal("старое подтверждение относится к новому поколению", err)
	}
	ctx = worker.WithOperationID(parent, 4)
	reopenedDir, err := pool.OpenStateRoot(ctx, path, resources)
	if err != nil {
		t.Fatal(err)
	}
	reopenedFile, err := reopenedDir.OpenObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: 1}, platform.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	reopenedPages, err := document.OpenPageStore(ctx, reopenedFile, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := document.LoadHistory(ctx, reopenedPages, history.Reference())
	if err != nil || restored.Snapshot() != history.Snapshot() {
		t.Fatal("restart повторил/потерял транзакцию", err)
	}
	if err = reopenedFile.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = reopenedDir.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
