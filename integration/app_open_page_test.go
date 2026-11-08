//go:build integration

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
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestOpenedSourceFirstScreenSupportsBOMAndDoesNotReadWholeLargeFile(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен UNIEDIT_TEST_WORKER")
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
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
	parent, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 1000)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	index := app.NewOpenDocuments()
	inspector := worker.RemoteInspector{Pool: pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}
	text := []byte("я🙂\r\nследующая\n")
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE} {
		t.Run(string(encoding), func(t *testing.T) {
			encoder, err := source.NewEncoder(encoding, true)
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err = encoder.Feed(ctx, text, true, func(chunk []byte) error { raw = append(raw, chunk...); return nil }); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(base, string(encoding)+".txt")
			if err = os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			decision, err := index.Begin(ctx, inspector, app.OpenRequest{Path: path, ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			opened, err := app.ReadOpenedSource(ctx, pool, decision.Ticket, 256<<10)
			if err != nil {
				t.Fatal(err)
			}
			var shown []byte
			for _, fragment := range opened.Page.Fragments {
				shown = append(shown, fragment.Text...)
			}
			state := opened.Document.Snapshot()
			if !bytes.Equal(shown, text) || !state.Format.BOM || state.Format.Encoding != encoding || state.Format.InsertionEOL != document.CRLF || state.Mode != document.Browse || state.Recovery != document.NoRecovery || state.Dirty || !opened.ReadOnlyRequested || opened.Page.More {
				t.Fatal(state, string(shown))
			}
			if err = decision.Ticket.Abort(); err != nil {
				t.Fatal(err)
			}
		})
	}
	path := filepath.Join(base, "large.txt")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteAt(bytes.Repeat([]byte{'a'}, 1<<20), 0); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	decision, err := index.Begin(ctx, inspector, app.OpenRequest{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := app.ReadOpenedSource(ctx, pool, decision.Ticket, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	if !opened.Page.More || opened.Page.Bytes > 256<<10 || opened.Source.Version.Size != 1<<30 {
		t.Fatal(opened.Page.More, opened.Page.Bytes)
	}
	if err = decision.Ticket.Abort(); err != nil {
		t.Fatal(err)
	}
	// Замена между inspection и чтением не публикует SourceRoot.
	decision, err = index.Begin(ctx, inspector, app.OpenRequest{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("изменён"), 0600); err != nil {
		t.Fatal(err)
	}
	if result, err := app.ReadOpenedSource(ctx, pool, decision.Ticket, 256<<10); result != nil || !errors.Is(err, source.ErrStaleSource) {
		t.Fatal(result, err)
	}
	if err = decision.Ticket.Abort(); err != nil {
		t.Fatal(err)
	}
}
