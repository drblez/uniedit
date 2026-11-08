//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

type countedRemoteReader struct {
	file              *worker.RemoteFile
	bytes, calls, max uint64
}

func (r *countedRemoteReader) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	r.calls++
	r.max = max(r.max, uint64(len(data)))
	n, err := r.file.ReadAt(ctx, data, offset)
	r.bytes += uint64(n)
	return n, err
}

// Только harness знает повторяемый формат fixtures; production reader не имеет
// полного индекса и получает исходные номера как известные/неизвестные отдельно.
func TestFoundationLargeFixtureFragments(t *testing.T) {
	fixtureRoot := os.Getenv("UNIEDIT_TEST_FIXTURES")
	if fixtureRoot == "" {
		t.Skip("большие fixtures задаются сценарием foundation")
	}
	if !filepath.IsAbs(fixtureRoot) || !filepath.IsAbs(os.Getenv("UNIEDIT_TEST_WORKER")) {
		t.Fatal("требуются абсолютные пути fixtures и worker")
	}
	pool, err := worker.NewPool(os.Getenv("UNIEDIT_TEST_WORKER"), worker.DefaultIOPolicy())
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
	parent, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 900)
	resources := []worker.ResourceKey{{Generation: 1}}
	var evidence []map[string]any
	for _, fixture := range []struct {
		name     string
		size     uint64
		encoding document.Encoding
		rowBytes uint64
	}{
		{"search-1gib.log", 1 << 30, document.UTF8, 1024},
		{"browse-4gib.log", 4 << 30, document.UTF8, 1024},
		{"lf-4gib.txt", 4 << 30, document.UTF8, 1},
		{"line-100mib.txt", 100 << 20, document.UTF8, 0},
		{"line-cp866-100mib.txt", 100 << 20, document.CP866, 0},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			file, err := pool.OpenSource(ctx, worker.ViewportRole, filepath.Join(fixtureRoot, "large", fixture.name), resources)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := file.Close(ctx); err != nil {
					t.Error(err)
				}
			}()
			metadata, err := file.SourceMetadata(ctx)
			if err != nil || metadata.Size != fixture.size {
				t.Fatal(metadata, err)
			}
			version := source.SourceVersion{Generation: 1, Identity: metadata.Identity, Size: metadata.Size, Modified: metadata.Modified}
			counter := &countedRemoteReader{file: file}
			reader, err := source.NewPagedReader(counter, version, source.PageConfig{PageBytes: 64 << 10, CacheBytes: 128 << 10})
			if err != nil {
				t.Fatal(err)
			}
			for index, offset := range []uint64{0, fixture.size / 2, fixture.size - (64 << 10)} {
				start := document.DocPosition{RootID: 7, PieceID: 1, Offset: offset}
				request := view.ViewportRequest{DocumentID: 1, RootID: 7, Revision: 2, WindowGeneration: uint64(index + 1), Start: start, PageBytes: 64 << 10, FragmentBytes: 8 << 10}
				lineNumber, lineStart := uint64(1), uint64(0)
				if fixture.rowBytes != 0 {
					lineNumber, lineStart = offset/fixture.rowBytes+1, offset/fixture.rowBytes*fixture.rowBytes
				}
				raw := view.RawProjection{PieceID: 1, FileStart: offset, PieceOffset: offset, Length: fixture.size - offset, Encoding: fixture.encoding, OriginalLine: view.LineReference{Number: document.Count{Known: true, Value: lineNumber}, Start: document.DocPosition{RootID: 7, PieceID: 1, Offset: lineStart}}, ContinuesBefore: offset != lineStart}
				before := counter.bytes
				page, err := view.ReadProjection(ctx, reader, request, raw, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !page.More || page.Bytes > uint64(request.PageBytes) || len(page.Fragments) == 0 || counter.bytes-before > 128<<10 || counter.max > 64<<10 || reader.Stats().Bytes > 128<<10 {
					t.Fatal("нарушен рабочий бюджет", page.Bytes, counter.bytes-before, reader.Stats())
				}
				position, err := page.Position(0, 2, uint64(index+1))
				if err != nil || position != start {
					t.Fatal("потеряны координаты >2 ГиБ", position, err)
				}
				for _, fragment := range page.Fragments {
					if len(fragment.Text) > 8<<10 || !utf8.Valid(fragment.Text) {
						t.Fatal("неограниченный/невалидный фрагмент")
					}
					if fixture.rowBytes == 0 {
						text := []byte("A")
						if fixture.encoding == document.CP866 {
							text = []byte("░")
						}
						if !bytes.Equal(fragment.Text, bytes.Repeat(text, len(fragment.Text)/len(text))) || fragment.OriginalLine.Number.Value != 1 || !fragment.ContinuesAfter {
							t.Fatal("часть длинной строки искажена")
						}
					} else if fixture.rowBytes == 1 {
						if string(fragment.Text) != "\n" || fragment.OriginalLine.Number.Value != fragment.Range.Start.Offset+1 {
							t.Fatal("потерян uint64 номер строки")
						}
					} else {
						prefix := "INFO  "
						if fixture.name == "search-1gib.log" && fragment.Range.Start.Offset/1024 < 1_000_000 {
							prefix = "ERROR "
						}
						expected := append(append([]byte(prefix), bytes.Repeat([]byte("A"), 1017)...), '\n')
						within := int(fragment.Range.Start.Offset % 1024)
						expected = expected[within : within+len(fragment.Text)]
						if !bytes.Equal(fragment.Text, expected) || fragment.OriginalLine.Number.Value != fragment.Range.Start.Offset/1024+1 {
							t.Fatal("контрольная строка искажена")
						}
					}
				}
				// Browse не содержит native text buffer, но сохраняет логические позиции.
				state := view.ViewState{ID: 1, DocumentID: 1, RootID: 7, Revision: 2, Mode: view.Browse, Projection: view.NoNativeBuffer, Cursor: start, Viewport: start}
				browse, err := view.New(state)
				if err != nil || browse.Snapshot() != state {
					t.Fatal("Browse state", err)
				}
				evidence = append(evidence, map[string]any{"fixture": fixture.name, "source_bytes": fixture.size, "offset": offset, "page_bytes": page.Bytes, "fragments": len(page.Fragments), "read_bytes": counter.bytes - before, "max_read_bytes": counter.max, "cache_bytes": reader.Stats().Bytes})
			}
		})
	}
	if t.Failed() {
		return
	}
	encoded, err := json.Marshal(map[string]any{"pages": evidence})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UNIEDIT_FOUNDATION_FRAGMENTS=%s", encoded)
}
