package lexbridge

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/highlight"
)

// Реальные временные файлы — тест адаптера; production IO принадлежит worker gate.
type diskStreams struct {
	files                          [5]*os.File
	reads, maxRead, maxWrite       int
	stale, panicSource, shortWrite bool
	cancel                         context.CancelFunc
	cancelAfter                    int
}

func newStreams(t *testing.T, text string) *diskStreams {
	t.Helper()
	streams := &diskStreams{}
	for index := range streams.files {
		file, err := os.CreateTemp(t.TempDir(), "stream")
		if err != nil {
			t.Fatal(err)
		}
		streams.files[index] = file
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := streams.files[Source].WriteString(text); err != nil {
		t.Fatal(err)
	}
	return streams
}
func (s *diskStreams) Check(ctx context.Context) error {
	if s.stale {
		return &Error{Status: Stale}
	}
	return ctx.Err()
}
func (s *diskStreams) Read(ctx context.Context, stream Stream, offset uint64, out []byte) (int, error) {
	if err := s.Check(ctx); err != nil {
		return 0, err
	}
	if s.panicSource && stream == Source {
		panic("private source text")
	}
	s.reads++
	s.maxRead = max(s.maxRead, len(out))
	if s.cancel != nil && s.reads >= s.cancelAfter {
		s.cancel()
		return 0, ctx.Err()
	}
	return s.files[stream].ReadAt(out, int64(offset))
}
func (s *diskStreams) Write(ctx context.Context, stream Stream, offset uint64, data []byte) (int, error) {
	if err := s.Check(ctx); err != nil {
		return 0, err
	}
	if stream == Source {
		return 0, &Error{Status: Invalid}
	}
	s.maxWrite = max(s.maxWrite, len(data))
	if s.shortWrite {
		return 0, nil
	}
	return s.files[stream].WriteAt(data, int64(offset))
}
func requestFor(t *testing.T, language highlight.Language, text string) Request {
	t.Helper()
	key, err := highlight.RootKey(1, 1, language)
	if err != nil {
		t.Fatal(err)
	}
	return Request{OperationID: 7, GenerationID: 1, Key: key, SourceBytes: uint64(len(text)), CacheBytes: 256 << 10, PageBytes: 17}
}
func TestNativeCatalogEqualsClosedGoCatalog(t *testing.T) {
	for id := uint8(2); id < 20; id++ {
		language, err := highlight.LanguageFromID(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Configuration(language); err != nil {
			t.Fatal(language, err)
		}
	}
	if _, err := Configuration(highlight.Log); StatusOf(err) != Unsupported {
		t.Fatal(err)
	}
}
func TestActualNativeBaselineWritesPagedFilesWithoutQt(t *testing.T) {
	for _, test := range []struct {
		language highlight.Language
		text     string
	}{
		{highlight.JSON, "{\r\n\"ключ\":\"я😀\\u1234\",\"ok\":true\r\n}"},
		{highlight.XML, "<r a=\"x\"><![CDATA[x < y]]><!-- c --><x/>\r\n</r>"},
		{highlight.JSON, ""},
		{highlight.JSON, "{\"partial\": [1,"},
	} {
		t.Run(string(test.language)+test.text[:min(3, len(test.text))], func(t *testing.T) {
			files := newStreams(t, test.text)
			request := requestFor(t, test.language, test.text)
			result, err := Run(context.Background(), request, files)
			if err != nil {
				t.Fatal(err)
			}
			if result.OperationID != 7 || result.GenerationID != 1 || result.StyleBytes != uint64(len(test.text)) || result.StateBytes != result.FoldBytes || result.PeakCacheBytes > request.CacheBytes {
				t.Fatal(result)
			}
			if files.maxRead > 17 || files.maxWrite > 17 {
				t.Fatal(files.maxRead, files.maxWrite)
			}
			for stream, expected := range map[Stream]uint64{Styles: result.StyleBytes, States: result.StateBytes, Folds: result.FoldBytes} {
				info, err := files.files[stream].Stat()
				if err != nil || uint64(info.Size()) != expected {
					t.Fatal(stream, info, err)
				}
				if err = files.files[stream].Sync(); err != nil {
					t.Fatal(err)
				}
			}
			source := make([]byte, len(test.text))
			if _, err = files.files[Source].ReadAt(source, 0); err != nil && !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			if string(source) != test.text {
				t.Fatal("lexer изменил исходный текст")
			}
		})
	}
}
func TestCallbackCancelStalePanicAndShortWriteNeverSucceed(t *testing.T) {
	text := strings.Repeat("{\"x\":true}\n", 1000)
	for _, mode := range []string{"cancel", "stale", "panic", "short"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			files := newStreams(t, text)
			want := IOFailure
			switch mode {
			case "cancel":
				files.cancel = cancel
				files.cancelAfter = 20
				want = Cancelled
			case "stale":
				files.stale = true
				want = Stale
			case "panic":
				files.panicSource = true
				want = Failure
			case "short":
				files.shortWrite = true
			}
			result, err := Run(ctx, requestFor(t, highlight.JSON, text), files)
			if err == nil || result != (Result{}) || StatusOf(err) != want {
				t.Fatal(result, err, StatusOf(err))
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatal("текст panic попал в ошибку")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if mode == "panic" {
				var native *Error
				if !errors.As(err, &native) || len(native.DiagnosticTrace().Frames()) == 0 {
					t.Fatal("нет безопасного стека panic", err)
				}
			}
		})
	}
}
func TestMalformedRequestIsRejectedBeforeNativeIO(t *testing.T) {
	for _, change := range []func(*Request){
		func(r *Request) { r.OperationID = 0 }, func(r *Request) { r.SourceBytes = math.MaxUint64 },
		func(r *Request) { r.CacheBytes = MaxCacheBytes + 1 }, func(r *Request) { r.PageBytes = 0 },
		func(r *Request) { r.Key.Lexer = "python" }, func(r *Request) { r.Key.PropertiesHash[0] ^= 1 },
	} {
		files := newStreams(t, "{}")
		request := requestFor(t, highlight.JSON, "{}")
		change(&request)
		if _, err := Run(context.Background(), request, files); StatusOf(err) != Invalid || files.reads != 0 {
			t.Fatal(err, files.reads)
		}
	}
}

// TestDevelopmentLanguagesProduceSemanticStyles выполняет настоящие лексеры на дисковых страницах.
func TestDevelopmentLanguagesProduceSemanticStyles(t *testing.T) {
	for _, item := range []struct {
		language highlight.Language
		text     string
	}{
		{highlight.CPP, "int main() { /* comment */ return 42; }\n"},
		{highlight.Go, "package main\n// comment\nfunc main() { println(`text`) }\n"},
		{highlight.Python, "# comment\ndef greet():\n    return \"text\"\n"},
		{highlight.JavaScript, "// comment\nconst text = `hello`;\n"},
		{highlight.SQL, "-- comment\nSELECT name FROM users WHERE id = 42;\n"},
		{highlight.Shell, "#!/bin/sh\nif true; then echo \"$HOME\"; fi\n"},
		{highlight.HTML, "<html><body class=\"x\">text</body></html>\n"},
		{highlight.CSS, "/* comment */\nbody { color: \"red\"; }\n"},
		{highlight.YAML, "# comment\nname: true\n"},
		{highlight.Markdown, "# Title\n**bold** and `code`\n"},
		{highlight.INI, "; comment\n[section]\nkey=value\n"},
		{highlight.Makefile, "# comment\nall: target\n\techo $(VALUE)\n"},
		{highlight.Diff, "--- old\n+++ new\n@@ -1 +1 @@\n-old\n+new\n"},
		{highlight.Rust, "// comment\nfn main() { let x = \"text\"; }\n"},
		{highlight.Java, "// comment\npublic class Main { int value = 42; }\n"},
		{highlight.CSharp, "// comment\npublic class Main { string value = \"text\"; }\n"},
	} {
		t.Run(string(item.language), func(t *testing.T) {
			files := newStreams(t, item.text)
			if _, err := Run(context.Background(), requestFor(t, item.language, item.text), files); err != nil {
				t.Fatal(err)
			}
			styles := make([]byte, len(item.text))
			if _, err := files.files[Styles].ReadAt(styles, 0); err != nil {
				t.Fatal(err)
			}
			colored := false
			for _, style := range styles {
				if highlight.RoleOf(item.language, style) != highlight.PlainText {
					colored = true
					break
				}
			}
			if !colored {
				t.Fatal("лексер не выделил ни одного синтаксического элемента")
			}
		})
	}
}
