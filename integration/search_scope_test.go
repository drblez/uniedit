//go:build integration

package integration_test

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestSearchScopeUsesRealWorkersAndPublishesOnlyDurableResults проверяет полный
// путь app→каталог→семь codecs и двоичные файлы→matcher→result store→общий manifest.
func TestSearchScopeUsesRealWorkersAndPublishesOnlyDurableResults(t *testing.T) {
	for _, regexp := range []bool{false, true} {
		name := "literal"
		if regexp {
			name = "regexp"
		}
		t.Run(name, func(t *testing.T) {
			f := newRemoteMatchFixture(t)
			base := t.TempDir()
			formats := make(map[string]document.Format)
			for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
				format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.LF}
				encoder, err := source.NewEncoder(encoding, format.BOM)
				if err != nil {
					t.Fatal(err)
				}
				var bytes []byte
				if err = encoder.Feed(f.ctx, []byte("ERROR ERROR\r\nmiss\rERROR"), true, func(part []byte) error { bytes = append(bytes, part...); return nil }); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(base, string(encoding)+".log")
				if err = os.WriteFile(path, bytes, 0600); err != nil {
					t.Fatal(err)
				}
				formats[path] = format
			}
			// Префикс UTF-32 читается как UTF-16LE с BOM, а двоичный файл — как UTF-8
			// с недопустимыми байтами: поиск идёт во всех файлах без пропусков.
			if err := os.WriteFile(filepath.Join(base, "utf32-prefix"), []byte{0xff, 0xfe, 0, 0, 'E', 0, 0, 0}, 0600); err != nil {
				t.Fatal(err)
			}
			const binaryLine = "\x00\xffERROR\xe2\x82"
			if err := os.WriteFile(filepath.Join(base, "binary.bin"), []byte(binaryLine+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			request := search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Regexp: regexp, Scope: search.DirectoryScope, Directory: base, Recursive: true}
			if regexp {
				request.Pattern = `(?P<hit>ERROR)`
			}
			query, err := search.QueryHash(request, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
			if err != nil {
				t.Fatal(err)
			}
			identity := result.Identity{SetID: 1, Generation: 1, QuerySHA256: query}
			dir, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
			if err != nil {
				t.Fatal(err)
			}
			open := func(id uint64) *worker.RemoteFile {
				file, err := dir.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: id, Generation: 1}, platform.CreateNew)
				if err != nil {
					t.Fatal(err)
				}
				return file
			}
			store, err := result.Create(f.ctx, result.Backends{Metadata: open(3), Payload: open(4), Index: open(5)}, identity)
			if err != nil {
				t.Fatal(err)
			}
			journal, err := app.OpenSearchRunJournal(f.ctx, open(6))
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := result.CreateLedger(f.ctx, open(7), open(8), identity)
			if err != nil {
				t.Fatal(err)
			}
			queue, err := search.CreatePathQueue(f.ctx, open(9), query)
			if err != nil {
				t.Fatal(err)
			}
			admit := func(ctx context.Context, bytes uint64) (func(), error) {
				if bytes > 128<<20 {
					return nil, search.ErrResource
				}
				return func() {}, ctx.Err()
			}
			scanner, err := app.NewSearchScanner(f.ctx, request, f.line, f.pattern, admit)
			if err != nil {
				t.Fatal(err)
			}
			defer scanner.Close()
			if err = dir.SyncCache(f.ctx); err != nil {
				t.Fatal(err)
			}
			published := 0
			runner := app.SearchScopeRunner{Request: request, Store: store, Ledger: ledger, Journal: journal, Scanner: scanner, Walker: &worker.DirectoryWalker{Pool: f.pool, Queue: queue}, Open: func(ctx context.Context, target search.SearchTarget, id uint64) (*app.SearchInput, error) {
				var explicit *document.Format
				if format, ok := formats[target.Path]; ok {
					explicit = &format
				}
				return app.OpenSearchFile(ctx, f.pool, target, document.RootID(id), explicit, f.line)
			}, Published: func(state app.SearchRunState) error {
				actual, err := journal.Load(f.ctx)
				if err != nil || actual.Boundary != state.Boundary || actual.Ledger != state.Ledger {
					t.Fatal(actual, state, err)
				}
				published++
				return nil
			}}
			report, err := runner.Run(f.ctx)
			if err != nil || report.Completeness != result.Completed || !report.State.Completed || report.State.Boundary.Rows != 15 || report.State.Boundary.Matches != 22 || report.State.Ledger.Sources != 9 || report.State.Ledger.Skips != 0 || published < 9 {
				t.Fatal(report, published, err)
			}
			rows, err := store.ReadPage(f.ctx, 0, 256)
			if err != nil || len(rows) != 15 {
				t.Fatal(rows, err)
			}
			page, err := (app.ResultPageReader{Store: store, Ledger: ledger}).Page(f.ctx, qt.ResultsState{ID: 1, Generation: 1, Sequence: 1, Rows: 15, Matches: 22, Sources: 9, Skips: 0, Completeness: 3, Actuality: 1, Title: "Поиск"}, 0, 128)
			if err != nil || binary.LittleEndian.Uint32(page[40:44]) != 15 {
				t.Fatal(len(page), err)
			}
			for i, row := range rows {
				record, err := ledger.ReadSource(f.ctx, row.SourceID)
				if err != nil || record.Target.Path == "" || row.Version.Source == nil {
					t.Fatal(record, row, err)
				}
				if row.SourceLine != 1 && row.SourceLine != 3 {
					t.Fatal(i, row.SourceLine)
				}
				text := ""
				if err = store.ReadPayload(f.ctx, row.PayloadRef, 0, row.PayloadRef.Length, func(part []byte) error { text += string(part); return nil }); err != nil {
					t.Fatal(err)
				}
				// Payload двоичной строки — байты проекции без замены на U+FFFD.
				if filepath.Base(record.Target.Path) == "binary.bin" {
					if text != binaryLine {
						t.Fatalf("%x", text)
					}
				} else if row.SourceLine == 1 && text != "ERROR ERROR" || row.SourceLine == 3 && text != "ERROR" {
					t.Fatal(text)
				}
				count := uint64(0)
				if err = store.ReadRanges(f.ctx, row.MatchRangesRef, func(hit result.MatchRange) error {
					if !hit.RawStart.Known || !hit.UTF8Start.Known || hit.Range.Start.RootID != row.Version.RootID {
						t.Fatal(hit)
					}
					count++
					return nil
				}); err != nil || count != row.MatchRangesRef.Count {
					t.Fatal(count, err)
				}
			}
		})
	}
}
