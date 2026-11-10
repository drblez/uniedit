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
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func TestActionEditorOneDiskHistoryAndRejectedInputNeverCommits(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		t.Run(string(encoding), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ctx = worker.WithOperationID(ctx, 81)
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
			directory, err := pool.OpenStateRoot(ctx, filepath.Join(t.TempDir(), "actions"), []worker.ResourceKey{{Generation: 1}})
			if err != nil {
				t.Fatal(err)
			}
			format := document.Format{Encoding: encoding, InsertionEOL: document.CRLF, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE}
			doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: 1, Mode: document.Browse, Format: format, Recovery: document.NoRecovery})
			if err != nil {
				t.Fatal(err)
			}
			editor, err := app.PrepareEditor(ctx, doc, nil, app.RemoteEditStorage{Directory: directory, Pool: pool}, app.EditorOptions{Generation: 1})
			if err != nil {
				t.Fatal(err)
			}
			whole, err := editor.WholeRange(ctx)
			if err != nil {
				t.Fatal(err)
			}
			text := []byte("café\r\n")
			if encoding != document.CP1252 {
				text = []byte("Привет\r\n")
			}
			if encoding == document.UTF8 || encoding == document.UTF16LE || encoding == document.UTF16BE {
				text = []byte("Привет🙂\r\n")
			}
			if err = editor.Replace(ctx, 2, whole, 1, func(emit func([]byte) error) error {
				for _, value := range text {
					if err := emit([]byte{value}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			read := func(want []byte) {
				t.Helper()
				whole, err := editor.WholeRange(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var got bytes.Buffer
				if err = editor.StreamUTF8(ctx, whole, func(data []byte) error { _, err := got.Write(data); return err }); err != nil || !bytes.Equal(got.Bytes(), want) {
					t.Fatal("root text", got.Bytes(), err)
				}
			}
			read(text)
			if !doc.Snapshot().Dirty || doc.Snapshot().Revision != 3 {
				t.Fatal(doc.Snapshot())
			}
			if err = editor.StepHistory(ctx, 3, false); err != nil {
				t.Fatal(err)
			}
			read(nil)
			if err = editor.StepHistory(ctx, 4, true); err != nil {
				t.Fatal(err)
			}
			read(text)
			before, head := doc.Snapshot(), editor.History.Reference()
			if err = doc.SetReadOnly(true); err != nil {
				t.Fatal(err)
			}
			whole, err = editor.WholeRange(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err = editor.Replace(ctx, before.Revision, whole, 2, nil); !errors.Is(err, document.ErrReadOnly) {
				t.Fatal(err)
			}
			if _, err = document.PrepareTransaction(ctx, doc, editor.Root, whole, document.PieceStream{}, format, nil); !errors.Is(err, document.ErrReadOnly) {
				t.Fatal("direct transaction bypassed ReadOnly", err)
			}
			if err = doc.SetReadOnly(false); err != nil {
				t.Fatal(err)
			}
			if err = editor.Replace(ctx, before.Revision-1, whole, 2, nil); !errors.Is(err, document.ErrStale) {
				t.Fatal(err)
			}
			// В UTF-8 байт FF — проекция недопустимого байта, которую Encoder
			// сохраняет как есть; в остальных кодировках он не представим.
			if encoding != document.UTF8 {
				if err = editor.Replace(ctx, before.Revision, whole, 2, func(emit func([]byte) error) error { return emit([]byte{0xff}) }); err == nil {
					t.Fatal("unrepresentable byte committed")
				}
			}
			if doc.Snapshot() != before || editor.History.Reference() != head {
				t.Fatal("rejected input changed model")
			}
			read(text)
			if err = editor.Log.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if status := session.ObserveProtection(editor.Log.Snapshot(), time.Now()); status.BlockInput || status.DurableSequence != status.CommittedSequence {
				t.Fatal(status)
			}
			if err = directory.Close(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
