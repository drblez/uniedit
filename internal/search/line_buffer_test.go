package search

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// testLineScratch даёт реальный временный файл и измеряет максимальную порцию.
type testLineScratch struct {
	file     *os.File
	maxWrite int
	fail     error
	short    bool
}

// ReadAt заимствует caller buffer только на время синхронного тестового чтения.
func (s *testLineScratch) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.file.ReadAt(data, offset)
}

// WriteAt вводит управляемую ошибку/short write до изменения файлового префикса.
func (s *testLineScratch) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	s.maxWrite = max(s.maxWrite, len(data))
	if s.fail != nil {
		return 0, s.fail
	}
	if s.short {
		return len(data) - 1, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.file.WriteAt(data, offset)
}

// lineScratch создаёт принадлежащий тесту файл и регистрирует его Close.
func lineScratch(t *testing.T) *testLineScratch {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "line.tmp"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	return &testLineScratch{file: file}
}

// encodedLines готовит только малый независимый образец всех поддержанных кодировок.
func encodedLines(t *testing.T, format document.Format, text string) []byte {
	t.Helper()
	encoder, err := source.NewEncoder(format.Encoding, format.BOM)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if err = encoder.Feed(t.Context(), []byte(text), true, func(data []byte) error { _, err := raw.Write(data); return err }); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

// TestPreparedLinesEveryCodecAndBoundary проверяет raw/UTF-8 координаты независимо
// от границ decoder chunks, включая BOM и смешанные CRLF/CR/LF.
func TestPreparedLinesEveryCodecAndBoundary(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.LF}
		text := "a\r\nb\rc\n\nd"
		if encoding != document.CP1252 {
			text = "я\r\nb\rc\n\nd"
		}
		raw := encodedLines(t, format, text)
		for step := 1; step <= len(raw); step++ {
			parts := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
			wantText := []string{parts[0], "b", "c", "", "d"}
			wantEOL := []document.EOL{document.CRLF, document.CR, document.LF, document.LF, ""}
			utf8Start, rawNext := uint64(0), uint64(0)
			preamble, _ := source.Preamble(format)
			rawNext = uint64(len(preamble))
			count := 0
			err := ScanLines(t.Context(), func(emit func([]byte) error) error {
				for offset := 0; offset < len(raw); offset += step {
					if err := emit(raw[offset:min(len(raw), offset+step)]); err != nil {
						return err
					}
				}
				return nil
			}, format, nil, func(line PreparedLine) error {
				if count >= len(wantText) {
					t.Fatal("лишняя строка", line)
				}
				var text strings.Builder
				if err := line.Stream(t.Context(), func(data []byte) error { _, err := text.Write(data); return err }); err != nil {
					return err
				}
				if line.Number != uint64(count+1) || line.UTF8Start != utf8Start || line.RawStart != rawNext || text.String() != wantText[count] || line.EOL != wantEOL[count] {
					t.Fatal(encoding, step, count, line, text.String(), utf8Start, rawNext)
				}
				utf8Start += line.Bytes
				switch line.EOL {
				case document.CRLF:
					utf8Start += 2
				case document.CR, document.LF:
					utf8Start++
				}
				rawNext = line.NextRaw
				count++
				return nil
			})
			if err != nil || count != len(wantText) || rawNext != uint64(len(raw)) {
				t.Fatal(encoding, step, count, err)
			}
		}
	}
}

// TestLongLineSpillsAndLiteralRemainsStreaming генерирует длинную строку без
// полноразмерного входного массива; чтение и запись остаются ограниченными порциями.
func TestLongLineSpillsAndLiteralRemainsStreaming(t *testing.T) {
	scratch := lineScratch(t)
	chunk := []byte(strings.Repeat("я", 16<<10))
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	budget := &testAdmission{limit: 1 << 20}
	matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: "ERROR", CaseSensitive: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	defer matcher.Close()
	count := 0
	err = ScanLines(t.Context(), func(emit func([]byte) error) error {
		for i := 0; i < 100; i++ {
			if err := emit(chunk); err != nil {
				return err
			}
		}
		return emit([]byte("ERROR\nsmall\n"))
	}, format, scratch, func(line PreparedLine) error {
		count++
		if count == 1 {
			if len(line.short) != 0 || line.scratch == nil || line.Bytes != uint64(len(chunk))*100+5 {
				t.Fatal(line)
			}
			matches := 0
			if err := matcher.ScanStream(t.Context(), func(emit func([]byte) error) error { return line.Stream(t.Context(), emit) }, func(m Match) error {
				if m.Start != uint64(len(chunk))*100 || m.End != line.Bytes {
					t.Fatal(m)
				}
				matches++
				return nil
			}); err != nil || matches != 1 {
				t.Fatal(matches, err)
			}
			if err := line.Materialize(t.Context(), budget.reserve, func([]byte) error { t.Fatal("небезопасная materialize"); return nil }); !errors.Is(err, ErrResource) {
				t.Fatal(err)
			}
		} else if string(line.short) != "small" || line.scratch != nil {
			t.Fatal("хвост предыдущей строки", line)
		}
		return nil
	})
	if err != nil || count != 2 || scratch.maxWrite > lineBufferBytes {
		t.Fatal(count, scratch.maxWrite, err)
	}
}

// TestLinePreparationFailureKeepsPreviousLines не публикует текущую строку после
// ENOSPC, short write и отмены; подготовленный префикс остаётся точным.
func TestLinePreparationFailureKeepsPreviousLines(t *testing.T) {
	for _, scenario := range []string{"NoSpace", "ShortWrite", "Cancel"} {
		t.Run(scenario, func(t *testing.T) {
			scratch := lineScratch(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := errors.New("NoSpace")
			count := 0
			err := ScanLines(ctx, func(emit func([]byte) error) error {
				if err := emit([]byte("confirmed\n")); err != nil {
					return err
				}
				switch scenario {
				case "NoSpace":
					scratch.fail = want
				case "ShortWrite":
					scratch.short, want = true, io.ErrShortWrite
				case "Cancel":
					cancel()
					want = context.Canceled
				}
				return emit(bytes.Repeat([]byte("x"), lineBufferBytes+1))
			}, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, scratch, func(PreparedLine) error { count++; return nil })
			if !errors.Is(err, want) || count != 1 {
				t.Fatal(scenario, count, err)
			}
		})
	}
}

// TestScanLinesProjectsInvalidUnits публикует строки с недопустимыми единицами
// UTF-8, UTF-16 и CP1251 байтами проекции и точными raw-координатами при любой
// нарезке входа, включая незавершённую последовательность и нечётный байт в конце.
func TestScanLinesProjectsInvalidUnits(t *testing.T) {
	for _, fixture := range []struct {
		format document.Format
		raw    []byte
		want   []lineObservation
	}{
		{document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, []byte("confirmed\n\xff\x80\xe2\x82"), []lineObservation{
			{1, 0, 0, 9, 10, 9, document.LF, "confirmed"}, {2, 10, 10, 14, 14, 4, "", "\xff\x80\xe2\x82"}}},
		{document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}, []byte{0xff, 0xfe, 0, 0xd8, '\n', 0, 0x41}, []lineObservation{
			{1, 0, 2, 4, 6, 3, document.LF, "\xed\xa0\x80"}, {2, 4, 6, 7, 7, 3, "", "\xe0\x81\x81"}}},
		{document.Format{Encoding: document.CP1251, InsertionEOL: document.LF}, []byte("\x98\r\n"), []lineObservation{
			{1, 0, 0, 1, 3, 1, document.CRLF, "\x98"}}},
	} {
		for _, step := range []int{1, len(fixture.raw)} {
			var got []lineObservation
			err := ScanLines(t.Context(), func(emit func([]byte) error) error {
				for offset := 0; offset < len(fixture.raw); offset += step {
					if err := emit(fixture.raw[offset:min(len(fixture.raw), offset+step)]); err != nil {
						return err
					}
				}
				return nil
			}, fixture.format, nil, collectLines(t, &got))
			if err != nil || !reflect.DeepEqual(got, fixture.want) {
				t.Fatal(fixture.format.Encoding, step, got, err)
			}
		}
	}
}
