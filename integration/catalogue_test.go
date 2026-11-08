//go:build integration

package integration_test

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestStoreCataloguePersistentAVLHandlesStoreAndGenerationKeys(t *testing.T) {
	for _, order := range []string{"ascending", "descending", "shuffled"} {
		t.Run(order, func(t *testing.T) {
			ctx := context.Background()
			backend := newEditorPages(t)
			pages, err := document.OpenPageStore(ctx, backend, 1024)
			if err != nil {
				t.Fatal(err)
			}
			catalogue, err := document.CreateStoreCatalogue(ctx, pages, 7)
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]int, 257)
			for i := range ids {
				ids[i] = i
			}
			switch order {
			case "descending":
				sort.Sort(sort.Reverse(sort.IntSlice(ids)))
			case "shuffled":
				random := rand.New(rand.NewPCG(71, 98))
				random.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
			}
			type key struct{ ID, Generation uint64 }
			expected := map[key]document.StoreDescriptor{}
			var frozen *document.StoreCatalogue
			var last document.StoreDescriptor
			for index, i := range ids {
				id, generation := uint64(i%41+1), uint64(i/41+1)
				kind := document.BasePiece
				if i%2 == 1 {
					kind = document.AddPiece
				}
				builder, err := document.NewStoreBuilder(ctx, pages, newEditorPages(t), id, generation, kind, document.UTF8)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = builder.Append(ctx, []byte("raw")); err != nil {
					t.Fatal(err)
				}
				store, err := builder.Seal(ctx)
				if err != nil {
					t.Fatal(err)
				}
				next, err := catalogue.Put(ctx, store.Descriptor().Seal)
				if err != nil {
					t.Fatal(index, err)
				}
				if next == catalogue || next.Reference() == catalogue.Reference() {
					t.Fatal("новый store изменил прежний индекс")
				}
				catalogue = next
				last = store.Descriptor()
				expected[key{id, generation}] = last
				if index == 30 {
					frozen = catalogue
				}
			}
			if catalogue.Count() != 257 || catalogue.DocumentID() != 7 || frozen.Count() != 31 {
				t.Fatal(catalogue.Count(), frozen.Count())
			}
			count := pages.Stats().Pages
			duplicate, err := catalogue.Put(ctx, last.Seal)
			if err != nil || duplicate.Reference() != catalogue.Reference() || pages.Stats().Pages != count {
				t.Fatal("повторный descriptor создал запись", err)
			}
			loaded, err := document.LoadStoreCatalogue(ctx, pages, catalogue.Reference())
			if err != nil {
				t.Fatal(err)
			}
			var found []document.StoreDescriptor
			if err = loaded.Walk(ctx, func(d document.StoreDescriptor) error { found = append(found, d); return nil }); err != nil {
				t.Fatal(err)
			}
			if len(found) != len(expected) {
				t.Fatal(len(found))
			}
			for i, d := range found {
				if d != expected[key{d.ID, d.Generation}] {
					t.Fatal("descriptor подменён", d)
				}
				if i > 0 {
					p := found[i-1]
					if p.ID > d.ID || p.ID == d.ID && p.Generation >= d.Generation {
						t.Fatal("порядок каталога")
					}
				}
				before := backend.reads
				got, err := loaded.Lookup(ctx, d.ID, d.Generation)
				if err != nil || got != d || backend.reads-before > 32 {
					t.Fatal("lookup перестал быть логарифмическим", got, err, backend.reads-before)
				}
				piece := document.Piece{StoreID: d.ID, Generation: d.Generation, StoreBytes: d.Bytes, Length: d.Bytes, Kind: d.Kind, Encoding: d.Encoding}
				if got, err = loaded.ResolvePiece(ctx, piece); err != nil || got != d {
					t.Fatal(got, err)
				}
				piece.StoreBytes++
				if _, err = loaded.ResolvePiece(ctx, piece); !errors.Is(err, document.ErrStale) {
					t.Fatal(err)
				}
			}
			if _, err = loaded.Lookup(ctx, 999, 1); !errors.Is(err, document.ErrStoreNotFound) {
				t.Fatal(err)
			}
			stop := errors.New("потребитель остановлен")
			if err = loaded.Walk(ctx, func(document.StoreDescriptor) error { return stop }); !errors.Is(err, stop) {
				t.Fatal(err)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err = loaded.Walk(cancelled, func(document.StoreDescriptor) error { t.Fatal("после отмены"); return nil }); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			// Прежнее immutable поколение не получило поздние вставки.
			seen := 0
			if err = frozen.Walk(ctx, func(document.StoreDescriptor) error { seen++; return nil }); err != nil || seen != 31 {
				t.Fatal(seen, err)
			}
		})
	}
}
func TestStoreCatalogueRejectsChangedDescriptorForSameStoreAndFailedSync(t *testing.T) {
	ctx := context.Background()
	backend := newEditorPages(t)
	pages, err := document.OpenPageStore(ctx, backend, 1024)
	if err != nil {
		t.Fatal(err)
	}
	catalogue, err := document.CreateStoreCatalogue(ctx, pages, 1)
	if err != nil {
		t.Fatal(err)
	}
	seal := func(text string) document.StoreDescriptor {
		builder, err := document.NewStoreBuilder(ctx, pages, newEditorPages(t), 1, 1, document.AddPiece, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(ctx, []byte(text)); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return store.Descriptor()
	}
	first := seal("a")
	catalogue, err = catalogue.Put(ctx, first.Seal)
	if err != nil {
		t.Fatal(err)
	}
	changed := seal("b")
	before := catalogue.Reference()
	if _, err = catalogue.Put(ctx, changed.Seal); !errors.Is(err, document.ErrStale) || catalogue.Reference() != before {
		t.Fatal(err)
	}
	// Запрет публикации нового head после ошибки Sync не портит чтение прежнего.
	empty, err := document.CreateStoreCatalogue(ctx, pages, 2)
	if err != nil {
		t.Fatal(err)
	}
	backend.failSync = true
	if _, err = empty.Put(ctx, first.Seal); err == nil {
		t.Fatal("Sync failure потеряна")
	}
	if got, err := catalogue.Lookup(ctx, 1, 1); err != nil || got != first {
		t.Fatal(got, err)
	}
}

func TestCatalogueRecoveryVerifiesRawStoresThroughRealWorker(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx = worker.WithOperationID(ctx, 811)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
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
	dir, err := pool.OpenStateRoot(ctx, filepath.Join(base, "profile"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := dir.OpenObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: 7, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	rawName := platform.ObjectName{Kind: platform.BaseObject, ID: 1, Generation: 1}
	raw, err := dir.OpenObject(ctx, rawName, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	builder, err := document.NewStoreBuilder(ctx, pages, raw, 1, 1, document.BasePiece, document.UTF8)
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("я🙂\r\n")
	if _, err = builder.Append(ctx, text); err != nil {
		t.Fatal(err)
	}
	store, err := builder.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = raw.Close(ctx); err != nil {
		t.Fatal(err)
	}
	catalogue, err := document.CreateStoreCatalogue(ctx, pages, 7)
	if err != nil {
		t.Fatal(err)
	}
	catalogue, err = catalogue.Put(ctx, store.Descriptor().Seal)
	if err != nil {
		t.Fatal(err)
	}
	resolver := session.CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: func(ctx context.Context, d document.StoreDescriptor) (session.StoreFile, error) {
		kind := platform.BaseObject
		if d.Kind == document.AddPiece {
			kind = platform.AddObject
		}
		return dir.OpenObject(ctx, platform.ObjectName{Kind: kind, ID: d.ID, Generation: d.Generation}, platform.ReadOnly)
	}}
	if err = resolver.VerifyAll(ctx, nil); err != nil {
		t.Fatal(err)
	}
	piece, err := store.Piece(0, uint64(len(text)), document.Count{}, document.Count{})
	if err != nil {
		t.Fatal(err)
	}
	var copied []byte
	if err = resolver.WithPiece(ctx, piece, func(immutable *document.ImmutableStore) error {
		buffer := make([]byte, len(text))
		_, err := immutable.ReadAt(ctx, buffer, 0)
		copied = buffer
		return err
	}); err != nil || string(copied) != string(text) {
		t.Fatal(string(copied), err)
	}
	// Только fault injection: normal owner не изменяет sealed store.
	corrupt, err := dir.OpenObject(ctx, rawName, platform.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = corrupt.WriteAt(ctx, []byte{'x'}, 0); err != nil {
		t.Fatal(err)
	}
	if err = corrupt.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = corrupt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = resolver.VerifyAll(ctx, nil); !errors.Is(err, document.ErrCorruptPage) {
		t.Fatal("corrupt raw store принят", err)
	}
	if err = metadata.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = dir.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
