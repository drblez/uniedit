package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

type openInspector func(context.Context, string) (source.Metadata, error)

func (i openInspector) Inspect(ctx context.Context, path string) (source.Metadata, error) {
	return i(ctx, path)
}
func TestOpenIdentityReservesPendingAndActivatesExistingWithoutChangingBuffer(t *testing.T) {
	ctx := context.Background()
	tabs := NewOpenDocuments()
	identity := source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 4}
	writable := true
	inspector := openInspector(func(ctx context.Context, path string) (source.Metadata, error) {
		return source.Metadata{Identity: identity, CanonicalPath: path, Volume: source.Btrfs, Regular: true, LinkCount: 1, Permissions: source.Permissions{Readable: true, Writable: writable}}, ctx.Err()
	})
	// Путь строится от t.TempDir(): OpenFileSource принимает только абсолютный
	// локальный путь текущей ОС, а "/tmp/..." на Windows не имеет тома.
	dir := t.TempDir()
	request := OpenRequest{Path: filepath.Join(dir, "one")}
	first, err := tabs.Begin(ctx, inspector, request)
	if err != nil || first.Existing != 0 || first.Ticket == nil || first.Ticket.ReadOnly() {
		t.Fatal(first, err)
	}
	request.Path = filepath.Join(dir, "alias")
	if _, err = tabs.Begin(ctx, inspector, request); !errors.Is(err, document.ErrBusy) {
		t.Fatal("второй буфер на pending identity", err)
	}
	if err = first.Ticket.Complete(7); err != nil {
		t.Fatal(err)
	}
	request.ReadOnly = true
	again, err := tabs.Begin(ctx, inspector, request)
	if err != nil || again.Existing != 7 || again.Ticket != nil || first.Ticket.ReadOnly() {
		t.Fatal(again, err)
	}
	// Обычная внешняя замена файла меняет identity, несмотря на прежний путь.
	identity.FileLow++
	writable = false
	next, err := tabs.Begin(ctx, inspector, request)
	if err != nil || next.Ticket == nil || !next.Ticket.ReadOnly() {
		t.Fatal(next, err)
	}
	if err = next.Ticket.Complete(7); !errors.Is(err, document.ErrInvalid) {
		t.Fatal("повторный DocumentID", err)
	}
	if err = next.Ticket.Abort(); err != nil {
		t.Fatal(err)
	}
	if err = next.Ticket.Complete(8); !errors.Is(err, document.ErrStale) {
		t.Fatal("Abort ожил", err)
	}
	if err = tabs.Forget(7); err != nil {
		t.Fatal(err)
	}
	identity.FileLow--
	reopened, err := tabs.Begin(ctx, inspector, request)
	if err != nil || reopened.Ticket == nil {
		t.Fatal(reopened, err)
	}
	if err = reopened.Ticket.Abort(); err != nil {
		t.Fatal(err)
	}
}
func TestOpenInspectorRunsOutsideIndexMutexAndFailureDoesNotReserve(t *testing.T) {
	ctx := context.Background()
	tabs := NewOpenDocuments()
	inspector := openInspector(func(ctx context.Context, path string) (source.Metadata, error) {
		// Reentrant Forget не блокируется на I/O lock.
		if err := tabs.Forget(9); !errors.Is(err, document.ErrStale) {
			t.Fatal(err)
		}
		return source.Metadata{}, source.ErrAccessDenied
	})
	// Абсолютный путь текущей ОС: "/tmp/test" на Windows отвергается до инспекции.
	path := filepath.Join(t.TempDir(), "test")
	if _, err := tabs.Begin(ctx, inspector, OpenRequest{Path: path}); !errors.Is(err, source.ErrAccessDenied) {
		t.Fatal(err)
	}
	if len(tabs.identities) != 0 || len(tabs.documents) != 0 {
		t.Fatal("неудачная инспекция создала вкладку")
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tabs.Begin(cancelCtx, inspector, OpenRequest{Path: path}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
