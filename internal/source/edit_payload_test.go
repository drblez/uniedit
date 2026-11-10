package source

import (
	"bytes"
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"io"
	"testing"
)

// Малый полный буфер — тестовый oracle кодировки, production использует worker.
type editBackend struct {
	data             []byte
	writes, maxWrite int
}

func (b *editBackend) Size(context.Context) (uint64, error) { return uint64(len(b.data)), nil }
func (b *editBackend) ReadAt(_ context.Context, p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(b.data)) {
		return 0, io.EOF
	}
	n := copy(p, b.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (b *editBackend) WriteAt(_ context.Context, p []byte, off int64) (int, error) {
	if off != int64(len(b.data)) {
		return 0, document.ErrInvalid
	}
	b.writes++
	b.maxWrite = max(b.maxWrite, len(p))
	b.data = append(b.data, p...)
	return len(p), nil
}
func (b *editBackend) Sync(context.Context) error { return nil }
func payloadFixture(t *testing.T, encoding document.Encoding) (*EditPayload, *editBackend, *document.StoreBuilder) {
	t.Helper()
	pages, err := document.OpenPageStore(context.Background(), &editBackend{}, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	backend := &editBackend{}
	builder, err := document.NewStoreBuilder(context.Background(), pages, backend, 1, 1, document.AddPiece, encoding)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := NewEditPayload(builder)
	if err != nil {
		t.Fatal(err)
	}
	return payload, backend, builder
}
func TestEditPayloadPreservesEOLAndDoesNotInsertUTF16BOM(t *testing.T) {
	payload, backend, _ := payloadFixture(t, document.UTF16LE)
	text := bytes.Repeat([]byte("я😀\r\n\n\r"), 10000)
	// Native порция может разрезать даже UTF-8 sequence, codec carry это учитывает.
	for offset := 0; offset < len(text); {
		count := min(65537, len(text)-offset)
		if err := payload.Append(context.Background(), uint64(offset), text[offset:offset+count]); err != nil {
			t.Fatal(err)
		}
		offset += count
	}
	sealed, err := payload.Seal(context.Background(), uint64(len(text)))
	if err != nil {
		t.Fatal(err)
	}
	expected := bytes.Repeat([]byte{0x4f, 0x04, 0x3d, 0xd8, 0x00, 0xde, 0x0d, 0, 0x0a, 0, 0x0a, 0, 0x0d, 0}, 10000)
	if !bytes.Equal(backend.data, expected) || sealed.Descriptor().Bytes != uint64(len(expected)) {
		t.Fatal("BOM/EOL или surrogate pair изменены")
	}
	if backend.maxWrite > 64<<10 || backend.writes > 4 {
		t.Fatal("rune callback превратился в мелкие файловые записи", backend.maxWrite, backend.writes)
	}
}
func TestEditPayloadUnrepresentableMalformedAndSequenceAbortSeal(t *testing.T) {
	for _, test := range []struct {
		name          string
		encoding      document.Encoding
		bytes         []byte
		offset, total uint64
		want          error
	}{
		{"legacy", document.CP1251, []byte("😀"), 0, 4, ErrUnrepresentable},
		{"lone invalid byte", document.UTF16LE, []byte{0xff}, 0, 1, ErrUnrepresentable},
		{"incomplete triple", document.UTF16LE, []byte{0xed, 0xa0}, 0, 2, ErrUnrepresentable},
		{"after odd byte", document.UTF16BE, []byte{0xe0, 0x81, 0x81, 'A'}, 0, 4, ErrUnrepresentable},
		{"offset", document.UTF8, []byte("x"), 1, 1, document.ErrSequence},
		{"length", document.UTF8, []byte("x"), 0, 2, document.ErrSequence},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload, _, builder := payloadFixture(t, test.encoding)
			err := payload.Append(context.Background(), test.offset, test.bytes)
			if err == nil {
				_, err = payload.Seal(context.Background(), test.total)
			}
			if !errors.Is(err, test.want) {
				t.Fatal(err)
			}
			if _, err = builder.Seal(context.Background()); !errors.Is(err, document.ErrStoreFailed) {
				t.Fatal("ошибочный payload получил Seal", err)
			}
		})
	}
}

// TestEditPayloadRestoresProjectionBytes проверяет, что вставка проекции с
// недопустимыми единицами записывает их исходные байты без замены.
func TestEditPayloadRestoresProjectionBytes(t *testing.T) {
	for _, test := range []struct {
		encoding   document.Encoding
		projection []byte
		raw        []byte
	}{
		{document.UTF8, []byte{'A', 0xff, 0xf0, 0x9f}, []byte{'A', 0xff, 0xf0, 0x9f}},
		{document.UTF16LE, []byte("A\xed\xa0\x80\xe0\x81\x81"), []byte{0x41, 0, 0, 0xd8, 0x41}},
		{document.UTF16BE, []byte("\xed\xbf\xbfA"), []byte{0xdf, 0xff, 0, 0x41}},
		{document.CP1251, []byte("\x98Я"), []byte{0x98, 0xdf}},
	} {
		payload, backend, _ := payloadFixture(t, test.encoding)
		for i, b := range test.projection {
			if err := payload.Append(context.Background(), uint64(i), []byte{b}); err != nil {
				t.Fatal(test.encoding, err)
			}
		}
		if _, err := payload.Seal(context.Background(), uint64(len(test.projection))); err != nil || !bytes.Equal(backend.data, test.raw) {
			t.Fatalf("%s: %x вместо %x: %v", test.encoding, backend.data, test.raw, err)
		}
	}
}
