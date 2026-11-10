package search

import (
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestFindNextInputEveryCodecCursorAndNoWrap проверяет глобальные raw offsets,
// номер строки и EOF без перехода к началу на всех обязательных кодировках.
func TestFindNextInputEveryCodecCursorAndNoWrap(t *testing.T) {
	for _, codec := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		t.Run(string(codec), func(t *testing.T) {
			format := document.Format{Encoding: codec, BOM: codec == document.UTF16LE || codec == document.UTF16BE, InsertionEOL: document.CRLF}
			raw := encodedLines(t, format, "miss\r\nERROR ERROR\r\nERROR")
			version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: uint64(len(raw))}
			input, err := NewFileInput(SearchVersion{DocumentID: 1, Source: &version}, 3, format, prefixReader(raw), func(ctx context.Context) error { return ctx.Err() }, nil)
			if err != nil {
				t.Fatal(err)
			}
			budget := &testAdmission{limit: 4 << 20}
			matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: "ERROR", CaseSensitive: true}, budget.reserve)
			if err != nil {
				t.Fatal(err)
			}
			defer matcher.Close()
			scan := func(ctx context.Context, line PreparedLine, emit func(Match) error) error {
				return matcher.ScanStream(ctx, func(send func([]byte) error) error { return line.Stream(ctx, send) }, emit)
			}
			cursor := uint64(0)
			for index, wantLine := range []uint64{2, 2, 3} {
				found, ok, err := FindNextInput(t.Context(), input, scan, cursor, false)
				if err != nil || !ok || found.SourceLine != wantLine || found.Match.RawStart < cursor {
					t.Fatal(index, found, ok, err)
				}
				if index == 1 && found.Match.RuneColumn != 6 {
					t.Fatal(found)
				}
				cursor = found.Match.RawEnd
			}
			if _, ok, err := FindNextInput(t.Context(), input, scan, cursor, false); err != nil || ok {
				t.Fatal(ok, err)
			}
		})
	}
}

// TestFindNextInputEmptyHitProgressAndVerify проверяет только один пропуск
// нулевого совпадения на cursor и запрет результата после изменения источника.
func TestFindNextInputEmptyHitProgressAndVerify(t *testing.T) {
	job := testFileJob(t, "a\nb", &jobTestSink{})
	scan := func(ctx context.Context, line PreparedLine, emit func(Match) error) error { return emit(Match{}) }
	first, ok, err := FindNextInput(t.Context(), job.Input, scan, 0, false)
	if err != nil || !ok || first.SourceLine != 1 {
		t.Fatal(first, ok, err)
	}
	next, ok, err := FindNextInput(t.Context(), job.Input, scan, 0, true)
	if err != nil || !ok || next.SourceLine != 2 || next.Match.RawStart != 2 {
		t.Fatal(next, ok, err)
	}
	checks := 0
	job.Input.Verify = func(context.Context) error {
		checks++
		if checks > 1 {
			return source.ErrStaleSource
		}
		return nil
	}
	if _, ok, err := FindNextInput(t.Context(), job.Input, scan, 0, false); !errors.Is(err, source.ErrStaleSource) || ok {
		t.Fatal(ok, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := FindNextInput(ctx, job.Input, scan, 0, false); err == nil {
		t.Fatal("отмена не обработана")
	}
}
