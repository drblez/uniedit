//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestOpenDocumentsUsesWorkerAndDeduplicatesRealFileIdentity(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 900)
	original, alias := filepath.Join(base, "оригинал.txt"), filepath.Join(base, "другое имя.txt")
	if err = os.WriteFile(original, []byte("не изменять\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(original, alias); err != nil {
		t.Fatal(err)
	}
	tabs := app.NewOpenDocuments()
	inspector := worker.RemoteInspector{Pool: pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}
	opened, err := tabs.Begin(ctx, inspector, app.OpenRequest{Path: original})
	if err != nil || opened.Ticket == nil {
		t.Fatal(opened, err)
	}
	if _, err = tabs.Begin(ctx, inspector, app.OpenRequest{Path: alias}); !errors.Is(err, document.ErrBusy) {
		t.Fatal("pending не защищён", err)
	}
	if err = opened.Ticket.Complete(55); err != nil {
		t.Fatal(err)
	}
	duplicate, err := tabs.Begin(ctx, inspector, app.OpenRequest{Path: alias, ReadOnly: true})
	if err != nil || duplicate.Existing != 55 || duplicate.Ticket != nil {
		t.Fatal(duplicate, err)
	}
	if _, err = tabs.Begin(ctx, inspector, app.OpenRequest{Path: filepath.Join(base, "нет файла")}); err == nil {
		t.Fatal("несуществующий файл открыт")
	}
	if err = tabs.Forget(55); err != nil {
		t.Fatal(err)
	}
	readOnly, err := tabs.Begin(ctx, inspector, app.OpenRequest{Path: alias, ReadOnly: true})
	if err != nil || readOnly.Ticket == nil || !readOnly.Ticket.ReadOnly() {
		t.Fatal(readOnly, err)
	}
	if readOnly.Ticket.Source().Version.Identity != opened.Ticket.Source().Version.Identity {
		t.Fatal("identity alias изменена")
	}
	if err = readOnly.Ticket.Abort(); err != nil {
		t.Fatal(err)
	}
	// Смена inode под прежним именем создаёт новый источник.
	if err = os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(original, []byte("новый источник"), 0600); err != nil {
		t.Fatal(err)
	}
	replacement, err := tabs.Begin(ctx, inspector, app.OpenRequest{Path: original})
	if err != nil || replacement.Ticket == nil || replacement.Ticket.Source().Version.Identity == opened.Ticket.Source().Version.Identity {
		t.Fatal(replacement, err)
	}
	if replacement.Ticket.Source().Version.Identity.Validate() != nil {
		t.Fatal(source.ErrInvalidSource)
	}
	if err = replacement.Ticket.Abort(); err != nil {
		t.Fatal(err)
	}
}
