package source

import (
	"context"
	"errors"
	"io"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestReadRootUTF8EmitsProjection проверяет, что UTF-8 куски с недопустимыми
// байтами передаются без отказа, а остальные кодировки — проекцией.
func TestReadRootUTF8EmitsProjection(t *testing.T) {
	for _, test := range []struct {
		encoding   document.Encoding
		projection string
	}{
		{document.UTF8, "A\xe2\x82\xff\r\n\xf0\x9f"},
		{document.UTF16LE, "A\xed\xa0\x80B\xed\xbf\xbfя\r\n"},
		{document.UTF16BE, "\xed\xb0\x80🙂"},
		{document.CP1252, "A\x81\x9dé"},
		{document.CP1251, "\x98Я"},
	} {
		snapshot, resolver := serializeFixture(t, test.encoding, test.projection, document.Format{})
		err := snapshot.Use(context.Background(), func(root *document.Root, _ document.DocumentSnapshot) error {
			p, err := document.NewProvenance(root)
			if err != nil {
				return err
			}
			span, err := p.WholeRange(context.Background())
			if err != nil {
				return err
			}
			var text []byte
			if err = ReadRootUTF8(context.Background(), p, span, resolver, func(data []byte) error { text = append(text, data...); return nil }); err != nil {
				return err
			}
			if string(text) != test.projection {
				t.Fatalf("%s: ReadRootUTF8 выдал %x вместо %x", test.encoding, text, test.projection)
			}
			reader, err := NewRootUTF8Reader(context.Background(), root, resolver)
			if err != nil {
				return err
			}
			if text, err = io.ReadAll(reader); err != nil || string(text) != test.projection {
				t.Fatalf("%s: RootUTF8Reader выдал %x вместо %x: %v", test.encoding, text, test.projection, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(test.encoding, err)
		}
	}
}

// TestFileUTF8ReaderAndMappingUseProjection проверяет чтение и отображение файла
// UTF-16 с одиночным суррогатом и нечётным последним байтом.
func TestFileUTF8ReaderAndMappingUseProjection(t *testing.T) {
	raw := bytesAt{0xff, 0xfe, 0x41, 0, 0, 0xd8, 0x42}
	format := document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}
	reader, err := NewFileUTF8Reader(context.Background(), raw, uint64(len(raw)), format)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(reader)
	if err != nil || string(text) != "A\xed\xa0\x80\xe0\x81\x82" {
		t.Fatalf("%x %v", text, err)
	}
	span, err := MapFileUTF8Range(context.Background(), raw, uint64(len(raw)), format, 1, 1, 7)
	if err != nil || span.Start.Offset != 2 || span.End.Offset != 5 {
		t.Fatal(span, err)
	}
	if _, err = MapFileUTF8Range(context.Background(), raw, uint64(len(raw)), format, 1, 2, 2); !errors.Is(err, document.ErrInvalid) {
		t.Fatal("позиция внутри тройки отображена", err)
	}
}

func TestUTF8ValidatorAllChunkBoundariesAndMalformedInput(t *testing.T) {
	for _, text := range []string{"", "ASCII\r\n", "Привет🙂 café\x00", "𐀀\ufffd\U0010ffff"} {
		for cut := 0; cut <= len(text); cut++ {
			var validator UTF8Validator
			if err := validator.Feed([]byte(text[:cut]), false); err != nil {
				t.Fatal(cut, err)
			}
			if err := validator.Feed([]byte(text[cut:]), true); err != nil {
				t.Fatal(cut, err)
			}
		}
	}
	for _, data := range [][]byte{{0xff}, {0xc0, 0x80}, {0xed, 0xa0, 0x80}, {0xf4, 0x90, 0x80, 0x80}, {0x80, 0x80}, {0xf0, 0x9f, 0x99}, {0xe2, 'a'}, {'a', 0xf0, 0x9f, 0x99}} {
		for cut := 0; cut <= len(data); cut++ {
			var validator UTF8Validator
			err := validator.Feed(data[:cut], false)
			if err == nil {
				err = validator.Feed(data[cut:], true)
			}
			if !errors.Is(err, ErrInvalidEncoding) {
				t.Fatal(data, cut, err)
			}
			if err = validator.Feed([]byte("valid"), true); !errors.Is(err, ErrInvalidEncoding) {
				t.Fatal("failed validator resumed", err)
			}
		}
	}
}
