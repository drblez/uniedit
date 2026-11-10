//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// remoteMatchFixture владеет реальным pool и отдельными Bulk файлами строки/образца.
type remoteMatchFixture struct {
	ctx           context.Context
	pool          *worker.Pool
	line, pattern *worker.RemoteFile
	state         string
}

// newRemoteMatchFixture подготавливает чистые cache файлы и cleanup с Wait.
func newRemoteMatchFixture(t *testing.T) remoteMatchFixture {
	t.Helper()
	// TempDir создаётся до регистрации остановки pool: Cleanup выполняются в
	// обратном порядке, и каталог удаляется только после Wait worker, когда его
	// handles закрыты. На Windows открытый handle запрещает удаление каталога.
	state := filepath.Join(t.TempDir(), "state")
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
	// Корень состояния создаёт StateRole, как в рабочем режиме: Bulk открывает
	// только существующий private каталог, а у t.TempDir() на Windows
	// наследуемый DACL, который проверка владельца отвергает.
	root, err := pool.OpenStateRoot(ctx, state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err = root.Close(ctx); err != nil {
		t.Fatal(err)
	}
	dir, err := pool.OpenRootForRole(ctx, worker.BulkRole, state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	line, err := dir.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	pattern, err := dir.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 2, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	return remoteMatchFixture{ctx: ctx, pool: pool, line: line, pattern: pattern, state: state}
}

// writeRemoteMatchText загружает тестовый вход несколькими транспортными порциями.
func writeRemoteMatchText(t *testing.T, ctx context.Context, file *worker.RemoteFile, text string) {
	t.Helper()
	for offset := 0; offset < len(text); {
		end := min(len(text), offset+64<<10)
		if n, err := file.WriteAt(ctx, []byte(text[offset:end]), int64(offset)); err != nil || n != end-offset {
			t.Fatal(n, err)
		}
		offset = end
	}
}

// TestRemoteMatcherGroupNamesAreConfirmedAndChunked получает имя больше кадра
// и проверяет срок credit: names живут до release, не до terminal RPC ответа.
func TestRemoteMatcherGroupNamesAreConfirmedAndChunked(t *testing.T) {
	f := newRemoteMatchFixture(t)
	longName := strings.Repeat("N", 270000)
	pattern := "(?P<" + longName + ">a)(?P<word>b)?(c)?"
	writeRemoteMatchText(t, f.ctx, f.pattern, pattern)
	held := uint64(0)
	admit := func(ctx context.Context, n uint64) (func(), error) { held += n; return func() { held -= n }, ctx.Err() }
	m, err := worker.NewRemoteMatcher(f.ctx, search.SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true}, f.line, f.pattern, admit)
	if err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatal("preflight credit", held)
	}
	names, release, err := m.GroupNames(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if release == nil || held == 0 || len(names) != 4 || names[0] != "" || names[1] != longName || names[2] != "word" || names[3] != "" {
		t.Fatal("names/credit", len(names), held)
	}
	p, err := search.NewReplacement(f.ctx, "${"+longName+"}-$2-$$", names, admit)
	if err != nil {
		t.Fatal(err)
	}
	release()
	var out strings.Builder
	err = p.Emit(f.ctx, []search.Capture{{0, 1}, {0, 1}, {-1, -1}, {-1, -1}}, 1, func(b []byte) error { out.Write(b); return nil }, func(first, last uint64) error { out.WriteString("a"[first:last]); return nil })
	if err != nil || out.String() != "a--$" {
		t.Fatal(out.String(), err)
	}
	p.Close()
	if held != 0 {
		t.Fatal("credit retained", held)
	}
}

// TestRemoteMatcherConfirmsBeforeEmit проверяет полный набор >65536 совпадений,
// captures и запись через тот же Bulk из emit: callback начинается после ответа.
func TestRemoteMatcherConfirmsBeforeEmit(t *testing.T) {
	f := newRemoteMatchFixture(t)
	const count = 70001
	text, pattern := strings.Repeat("я", count), `(?P<letter>я)(x)?`
	writeRemoteMatchText(t, f.ctx, f.line, text)
	writeRemoteMatchText(t, f.ctx, f.pattern, pattern)
	held := uint64(0)
	admit := func(ctx context.Context, bytes uint64) (func(), error) {
		if bytes > 128<<20-held {
			return nil, search.ErrResource
		}
		held += bytes
		return func() { held -= bytes }, ctx.Err()
	}
	m, err := worker.NewRemoteMatcher(f.ctx, search.SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true}, f.line, f.pattern, admit)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	err = m.Scan(f.ctx, 0, uint64(len(text)), func(hit search.LineMatch) error {
		if hit.Match.Start != uint64(seen*2) || hit.Match.End != uint64(seen*2+2) || len(hit.Captures) != 3 || hit.Captures[2].Start != -1 {
			t.Fatal(seen, hit)
		}
		if seen == 0 {
			// Этот вызов завис бы, если callback начался до завершения regexp owner.
			if _, err := f.pattern.Size(f.ctx); err != nil {
				return err
			}
		}
		seen++
		return nil
	})
	if err != nil || seen != count || held != 0 {
		t.Fatal(seen, held, err)
	}
	// Допуск отвергает весь вызов, ни один emit не вызывается.
	reject, err := worker.NewRemoteMatcher(f.ctx, search.SearchRequest{Pattern: pattern, Regexp: true}, f.line, f.pattern, func(context.Context, uint64) (func(), error) { return nil, search.ErrResource })
	if reject != nil || !errors.Is(err, search.ErrResource) {
		t.Fatal(reject, err)
	}
}

// TestRemoteMatcherLargePattern проверяет образец больше IPC кадра. Небольшая
// семантика после синтаксических комментариев исключает зависимость от числа hits.
func TestRemoteMatcherLargePattern(t *testing.T) {
	f := newRemoteMatchFixture(t)
	// Большой класс с повторяющимися символами сворачивается parser в один range.
	pattern := "[" + strings.Repeat("a", worker.MaxPayloadBytes+1) + "]"
	writeRemoteMatchText(t, f.ctx, f.line, "a")
	writeRemoteMatchText(t, f.ctx, f.pattern, pattern)
	admit := func(context.Context, uint64) (func(), error) { return func() {}, nil }
	m, err := worker.NewRemoteMatcher(f.ctx, search.SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true}, f.line, f.pattern, admit)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	if err = m.Scan(f.ctx, 0, 1, func(search.LineMatch) error { seen++; return nil }); err != nil || seen != 1 {
		t.Fatal(seen, err)
	}
}

// TestRemoteMatcherTimeLimitEmitsNothing проверяет отсутствие draft публикации
// и подтверждённый выход владельца через parent API.
func TestRemoteMatcherTimeLimitEmitsNothing(t *testing.T) {
	f := newRemoteMatchFixture(t)
	pattern := `.*[^A-Z]|[A-Z]`
	writeRemoteMatchText(t, f.ctx, f.line, strings.Repeat("A", 8192))
	writeRemoteMatchText(t, f.ctx, f.pattern, pattern)
	admit := func(context.Context, uint64) (func(), error) { return func() {}, nil }
	m, err := worker.NewRemoteMatcher(f.ctx, search.SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true, RegexpCallBudget: 20 * time.Millisecond}, f.line, f.pattern, admit)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = m.Scan(f.ctx, 0, 8192, func(search.LineMatch) error { t.Fatal("draft опубликован"); return nil })
	state := f.pool.Snapshots()[0]
	if err == nil || !state.WaitConfirmed || state.IO.Outcome != "TimeLimit" || time.Since(start) > time.Second {
		t.Fatal(err, state, time.Since(start))
	}
}
