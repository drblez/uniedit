package scripting

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"
)

// shortReader намеренно разрывает группы, padding и UTF-8 на границе порции.
type shortReader struct {
	input io.Reader
	size  int
}

// Read выдаёт не более size байт, сохраняя ошибки исходного reader.
func (r shortReader) Read(p []byte) (int, error) { return r.input.Read(p[:min(len(p), r.size)]) }

// TestBase64RFC4648AndBinary сопоставляет Lua независимому stdlib oracle.
func TestBase64RFC4648AndBinary(t *testing.T) {
	for _, url := range []bool{false, true} {
		for _, plain := range []string{"", "f", "fo", "foo", "foob", "fooba", "foobar", "Русский 🙂\x00\r\n\n\r", string([]byte{0, 255, 254, 128, 1}), strings.Repeat("а\r\n\x00", 24000)} {
			encoding := base64.StdEncoding
			if url {
				encoding = base64.URLEncoding
			}
			want := encoding.EncodeToString([]byte(plain))
			var encoded bytes.Buffer
			if err := TransformBase64(t.Context(), strings.NewReader(plain), &encoded, false, url); err != nil || encoded.String() != want {
				t.Fatal(url, len(plain), err)
			}
			var decoded bytes.Buffer
			if err := TransformBase64(t.Context(), strings.NewReader(encoded.String()), &decoded, true, url); err != nil || decoded.String() != plain {
				t.Fatal("decode", url, len(plain), err)
			}
		}
	}
}

// TestBase64EveryBoundary проверяет все смещения 1..9 и ASCII whitespace.
func TestBase64EveryBoundary(t *testing.T) {
	plain := "текст\x00\r\n" + string([]byte{255, 255, 254})
	for size := 1; size <= 9; size++ {
		for _, url := range []bool{false, true} {
			encoding := base64.StdEncoding
			if url {
				encoding = base64.URLEncoding
			}
			want := encoding.EncodeToString([]byte(plain))
			var output bytes.Buffer
			if err := TransformBase64(t.Context(), shortReader{strings.NewReader(plain), size}, &output, false, url); err != nil || output.String() != want {
				t.Fatal(size, url, err)
			}
			input := " \t\r\n" + strings.Join(strings.Split(want, ""), " \t\n") + "\v\f"
			output.Reset()
			if err := TransformBase64(t.Context(), shortReader{strings.NewReader(input), size}, &output, true, url); err != nil || output.String() != plain {
				t.Fatal("whitespace", size, url, err)
			}
		}
	}
}

// TestBase64RejectsInvalidAndSupportsRawURL проверяет канонический хвост.
func TestBase64RejectsInvalidAndSupportsRawURL(t *testing.T) {
	for _, input := range []string{"A", "AB", "AAB", "A===", "=AAA", "AA=A", "AA==AAAA", "AA==?", "AB==", "AAB=", "Zm9v\u00a0", "____", "AA==A"} {
		var output bytes.Buffer
		if err := TransformBase64(t.Context(), strings.NewReader(input), &output, true, false); !errors.Is(err, ErrBase64) {
			t.Fatal(input, err)
		}
	}
	for _, input := range []string{"Zg", "Zm8", "AA", "AAA"} {
		var output bytes.Buffer
		want, err := base64.RawStdEncoding.Strict().DecodeString(input)
		if err != nil {
			t.Fatal(err)
		}
		if err = TransformBase64(t.Context(), strings.NewReader(input), &output, true, false); err != nil || !bytes.Equal(output.Bytes(), want) {
			t.Fatal(input, err)
		}
	}
	for _, input := range []string{"Zg", "Zm8", "__8"} {
		var output bytes.Buffer
		want, err := base64.RawURLEncoding.Strict().DecodeString(input)
		if err != nil {
			t.Fatal(err)
		}
		if err = TransformBase64(t.Context(), strings.NewReader(input), &output, true, true); err != nil || !bytes.Equal(output.Bytes(), want) {
			t.Fatal(input, err)
		}
	}
}

// failingWriter инъецирует отказ записи до публикации выходного draft.
type failingWriter struct{}

// Write всегда сообщает синтетическую ошибку, не записывая bytes.
func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// TestBase64WriterFailure возвращает исходную ошибку I/O.
func TestBase64WriterFailure(t *testing.T) {
	if err := TransformBase64(t.Context(), strings.NewReader("text"), failingWriter{}, false, false); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

// TestParallelBase64Runtimes проверяет отсутствие общих mutable globals/bytecode.
func TestParallelBase64Runtimes(t *testing.T) {
	for _, plain := range []string{"один\x00", "two\r\n", string([]byte{255, 254, 1}), strings.Repeat("x", 20000)} {
		t.Run(plain[:min(3, len(plain))], func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			if err := TransformBase64(t.Context(), strings.NewReader(plain), &output, false, false); err != nil || output.String() != base64.StdEncoding.EncodeToString([]byte(plain)) {
				t.Fatal(err)
			}
		})
	}
}
