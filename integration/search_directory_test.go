//go:build integration && linux

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestDirectoryWorkerReturnsBoundedOriginalNamesAndClosesCapabilities проверяет
// настоящий helper: readonly открытие обычного каталога, страницы/UTF-8/ссылки,
// lossless invalid UTF-8 имя и отсутствие утечки после >16 циклов Open/Close.
func TestDirectoryWorkerReturnsBoundedOriginalNamesAndClosesCapabilities(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 130; i++ {
		if err := os.WriteFile(filepath.Join(base, "данные-"+strconv.Itoa(i)), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	invalidName := string([]byte{'b', 0xff})
	if err := os.WriteFile(filepath.Join(base, invalidName), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(base, "escape")); err != nil {
		t.Fatal(err)
	}
	pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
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
	ctx := worker.WithOperationID(t.Context(), 1)
	resources := []worker.ResourceKey{{Generation: 1}}
	directory, err := pool.OpenSearchDirectory(ctx, base, resources)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]string)
	for {
		entries, eof, err := directory.ReadPage(ctx)
		if err != nil || len(entries) > 64 {
			t.Fatal(len(entries), err)
		}
		for _, entry := range entries {
			name := string(entry.Name)
			if _, exists := seen[name]; exists {
				t.Fatal("дублированное имя", strconv.QuoteToASCII(name))
			}
			seen[name] = entry.Kind
		}
		if eof {
			break
		}
	}
	if len(seen) != 133 || seen["nested"] != "Directory" || seen["escape"] != "Link" || seen[invalidName] != "File" {
		t.Fatal("неверные типы/имена", len(seen), seen["nested"], seen["escape"], seen[invalidName])
	}
	if err = directory.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = directory.Close(ctx); err != nil {
		t.Fatal("повторный Close", err)
	}
	for i := 0; i < 20; i++ {
		directory, err := pool.OpenSearchDirectory(ctx, base, resources)
		if err != nil {
			t.Fatal(i, err)
		}
		if _, _, err = directory.ReadPage(ctx); err != nil {
			t.Fatal(i, err)
		}
		if err = directory.Close(ctx); err != nil {
			t.Fatal(i, err)
		}
	}
}

// TestDirectoryResumeChecksPrefixAfterOwnerExit подтверждает restart после
// настоящего Wait, границу внутри второй страницы и отсутствие повторов callbacks.
func TestDirectoryResumeChecksPrefixAfterOwnerExit(t *testing.T) {
	base, state := t.TempDir(), t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 140; i++ {
		if err := os.WriteFile(filepath.Join(base, "file-"+strconv.Itoa(i)), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	nested := filepath.Join(base, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "child"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := worker.WithOperationID(t.Context(), 1)
	open := func(mode platform.OpenMode) (*worker.Pool, *worker.RemoteFile) {
		pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			pool.Stop()
			wait, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := pool.Wait(wait); err != nil {
				t.Error(err)
			}
		})
		dir, err := pool.OpenRootForRole(ctx, worker.BulkRole, state, []worker.ResourceKey{{Generation: 1}})
		if err != nil {
			t.Fatal(err)
		}
		file, err := dir.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 1, Generation: 1}, mode)
		if err != nil {
			t.Fatal(err)
		}
		return pool, file
	}
	pool, file := open(platform.CreateNew)
	identity := sha256.Sum256([]byte("resume-directory"))
	queue, err := search.CreatePathQueue(ctx, file, identity)
	if err != nil {
		t.Fatal(err)
	}
	w := &worker.DirectoryWalker{Pool: pool, Queue: queue}
	seen := make(map[string]bool)
	stop := errors.New("управляемый сбой текущего кандидата")
	var cursor search.DirectoryCursor
	var current string
	err = w.Walk(ctx, base, true, func(c search.Candidate) error {
		if len(seen) == 89 {
			var err error
			cursor, err = w.Checkpoint(ctx)
			if err != nil {
				return err
			}
			current = c.Path
			return stop
		}
		seen[c.Path] = true
		return nil
	})
	if !errors.Is(err, stop) || cursor.Entries < 64 {
		t.Fatal(cursor, err)
	}
	pool.Stop()
	if err = pool.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	pool, file = open(platform.ReadWrite)
	queue, err = search.OpenPathQueue(ctx, file, identity, cursor.Queue)
	if err != nil {
		t.Fatal(err)
	}
	w = &worker.DirectoryWalker{Pool: pool, Queue: queue, Resume: &cursor}
	first := true
	err = w.Walk(ctx, base, true, func(c search.Candidate) error {
		if first && c.Path != current {
			t.Fatalf("пропущен текущий кандидат: %q != %q", c.Path, current)
		}
		first = false
		if seen[c.Path] {
			t.Fatal("повтор", c.Path)
		}
		seen[c.Path] = true
		return nil
	})
	if err != nil || len(seen) != 141 {
		t.Fatal(len(seen), err)
	}
	// Подменённый hash отвергается до callback, без притворного завершения.
	queue, err = search.OpenPathQueue(ctx, file, identity, cursor.Queue)
	if err != nil {
		t.Fatal(err)
	}
	cursor.PrefixSHA256[0] ^= 1
	w = &worker.DirectoryWalker{Pool: pool, Queue: queue, Resume: &cursor}
	err = w.Walk(ctx, base, true, func(search.Candidate) error { t.Fatal("непроверенный префикс"); return nil })
	if !errors.Is(err, search.ErrStaleArea) {
		t.Fatal(err)
	}
}

// TestDirectoryPlannerUsesDiskQueueAndExcludesOwnState проверяет полный рекурсивный
// план через реальные worker descriptors: ссылки/собственный растущий cache не читаются.
func TestDirectoryPlannerUsesDiskQueueAndExcludesOwnState(t *testing.T) {
	base := t.TempDir()
	nested, state := filepath.Join(base, "nested"), filepath.Join(base, "state")
	for _, path := range []string{nested, state} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(base, "a.log"), filepath.Join(nested, "b.log")} {
		if err := os.WriteFile(path, []byte("ERROR\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(base, "outside")); err != nil {
		t.Fatal(err)
	}
	pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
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
	ctx := worker.WithOperationID(t.Context(), 1)
	private, err := pool.OpenRootForRole(ctx, worker.BulkRole, state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer private.Close(ctx)
	file, err := private.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close(ctx)
	queue, err := search.CreatePathQueue(ctx, file, sha256.Sum256([]byte("directory-plan")))
	if err != nil {
		t.Fatal(err)
	}
	walker := &worker.DirectoryWalker{Pool: pool, Queue: queue, ExcludedRoots: []string{state}}
	request := search.SearchRequest{ID: 1, Pattern: "ERROR", Scope: search.DirectoryScope, Directory: base, Recursive: true}
	targets := make(map[string]bool)
	skips := make(map[string]int)
	err = search.PlanArea(ctx, request, walker, func(target search.SearchTarget) error {
		if target.Version.Source == nil || target.Version.Source.Validate() != nil {
			t.Fatal(target)
		}
		targets[target.Path] = true
		return nil
	}, func(skip search.SkippedFile) error { skips[skip.Reason]++; return nil })
	if err != nil || len(targets) != 2 || !targets[filepath.Join(base, "a.log")] || !targets[filepath.Join(nested, "b.log")] || skips["SymlinkSkipped"] != 1 || skips["PrivateStateExcluded"] != 1 {
		t.Fatal(targets, skips, err)
	}
	if boundary := queue.Boundary(); boundary.Head != boundary.Tail || boundary.Tail <= 64 {
		t.Fatal(boundary)
	}
}
