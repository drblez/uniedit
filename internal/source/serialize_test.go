package source

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

type serializePin struct{}

func (serializePin) Release() error { return nil }

type serializeRetainer struct{}

func (serializeRetainer) PinSnapshot(context.Context, document.SnapshotReferences) (document.SnapshotLease, error) {
	return serializePin{}, nil
}

func serializeFixture(t *testing.T, encoding document.Encoding, text string, target document.Format) (*document.RootSnapshot, PieceResolver) {
	t.Helper()
	ctx := context.Background()
	pages, err := document.OpenPageStore(ctx, &editBackend{}, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	backend := &editBackend{}
	builder, err := document.NewStoreBuilder(ctx, pages, backend, 1, 1, document.BasePiece, encoding)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := NewEditPayload(builder)
	if err != nil {
		t.Fatal(err)
	}
	for offset := 0; offset < len(text); {
		count := min(len(text)-offset, 256<<10)
		if err = payload.Append(ctx, uint64(offset), []byte(text[offset:offset+count])); err != nil {
			t.Fatal(err)
		}
		offset += count
	}
	store, err := payload.Seal(ctx, uint64(len(text)))
	if err != nil {
		t.Fatal(err)
	}
	if store == nil {
		t.Fatal("fixture должна иметь текст")
	}
	piece, err := store.Piece(0, store.Descriptor().Bytes, document.Count{}, document.Count{})
	if err != nil {
		t.Fatal(err)
	}
	format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.CRLF}
	if target != (document.Format{}) {
		format = target
	}
	root, err := document.CreateRoot(ctx, pages, 1, format, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }})
	if err != nil {
		t.Fatal(err)
	}
	history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: root.ID(), HistoryID: 1, Mode: document.EditWindowed, Format: format, Recovery: document.Protected})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := document.FreezeRoot(ctx, doc, root, history, serializeRetainer{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := snapshot.Close(); err != nil {
			t.Error(err)
		}
	})
	resolver := resolveRootPiece(func(_ context.Context, _ document.Piece, consume func(*document.ImmutableStore) error) error {
		return consume(store)
	})
	return snapshot, resolver
}

func TestSerializeFrozenWholeRootPreservesRawEncodingBOMAndMixedEOL(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		text := string(bytes.Repeat([]byte("A\r\nB\nC\r"), 10000))
		snapshot, resolver := serializeFixture(t, encoding, text, document.Format{})
		codec, err := NewRootSerializer(resolver)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		maxChunk := 0
		if err := snapshot.Serialize(context.Background(), codec, func(data []byte) error { maxChunk = max(maxChunk, len(data)); _, err := out.Write(data); return err }); err != nil {
			t.Fatal(encoding, err)
		}
		encoder, err := NewEncoder(encoding, encoding == document.UTF16LE || encoding == document.UTF16BE)
		if err != nil {
			t.Fatal(err)
		}
		var expected bytes.Buffer
		for offset := 0; offset < len(text); {
			count := min(64<<10, len(text)-offset)
			if err = encoder.Feed(context.Background(), []byte(text[offset:offset+count]), offset+count == len(text), func(data []byte) error { _, err := expected.Write(data); return err }); err != nil {
				t.Fatal(err)
			}
			offset += count
		}
		if !bytes.Equal(out.Bytes(), expected.Bytes()) || maxChunk > 64<<10 {
			t.Fatal("сохранено только окно/изменены raw bytes", encoding, maxChunk)
		}
		stop := errors.New("отказ writer")
		if err = snapshot.Serialize(context.Background(), codec, func([]byte) error { return stop }); !errors.Is(err, stop) {
			t.Fatal(err)
		}
	}
}

// TestSerializeKeepsInvalidUnitsRawAndRejectsTranscoding проверяет, что при
// прежней кодировке недопустимые единицы сохраняются побайтно, в UTF-8 —
// байтами проекции, а перекодирование в остальные кодировки останавливается
// ErrUnrepresentable.
func TestSerializeKeepsInvalidUnitsRawAndRejectsTranscoding(t *testing.T) {
	for _, test := range []struct {
		from       document.Encoding
		to         document.Format
		projection string
		want       []byte
		failure    error
	}{
		{document.UTF8, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, "A\xff\xe2\x82", []byte("A\xff\xe2\x82"), nil},
		{document.UTF16LE, document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}, "A\xed\xa0\x80", []byte{0xff, 0xfe, 0x41, 0, 0, 0xd8}, nil},
		{document.CP1252, document.Format{Encoding: document.CP1252, InsertionEOL: document.LF}, "\x81A", []byte{0x81, 0x41}, nil},
		{document.UTF16LE, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, "A\xed\xa0\x80", []byte("A\xed\xa0\x80"), nil},
		{document.CP1252, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, "\x81A", []byte("\x81A"), nil},
		{document.UTF8, document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}, "A\xff", nil, ErrUnrepresentable},
		{document.CP1252, document.Format{Encoding: document.CP1251, InsertionEOL: document.LF}, "\x81", nil, ErrUnrepresentable},
	} {
		snapshot, resolver := serializeFixture(t, test.from, test.projection, test.to)
		codec, err := NewRootSerializer(resolver)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = snapshot.Serialize(context.Background(), codec, func(data []byte) error { _, err := out.Write(data); return err })
		if test.failure != nil {
			if !errors.Is(err, test.failure) {
				t.Fatal(test.from, test.to.Encoding, err)
			}
		} else if err != nil || !bytes.Equal(out.Bytes(), test.want) {
			t.Fatal(test.from, test.to.Encoding, out.Bytes(), err)
		}
	}
}

func TestSerializeEncodingChangeIsStrictAndBOMAppearsOnce(t *testing.T) {
	for _, test := range []struct {
		from, to document.Encoding
		bom      bool
		text     string
		want     []byte
		failure  error
	}{
		{document.UTF8, document.UTF8, true, "A\r\n", []byte{0xef, 0xbb, 0xbf, 'A', 13, 10}, nil},
		{document.UTF16LE, document.UTF8, true, "я🙂\r\n", append([]byte{0xef, 0xbb, 0xbf}, []byte("я🙂\r\n")...), nil},
		{document.CP866, document.UTF16BE, true, "я░\r\n", []byte{0xfe, 0xff, 4, 0x4f, 0x25, 0x91, 0, 13, 0, 10}, nil},
		{document.UTF8, document.CP1251, false, "я🙂", nil, ErrUnrepresentable},
	} {
		format := document.Format{Encoding: test.to, BOM: test.bom, InsertionEOL: document.LF}
		snapshot, resolver := serializeFixture(t, test.from, test.text, format)
		codec, err := NewRootSerializer(resolver)
		if err != nil {
			t.Fatal(err)
		}
		before := snapshot.References()
		var out bytes.Buffer
		err = snapshot.Serialize(context.Background(), codec, func(data []byte) error { _, err := out.Write(data); return err })
		if test.failure != nil {
			if !errors.Is(err, test.failure) {
				t.Fatal(err)
			}
		} else if err != nil || !bytes.Equal(out.Bytes(), test.want) {
			t.Fatal(test.from, test.to, out.Bytes(), err)
		}
		if snapshot.References() != before {
			t.Fatal("serializer изменил snapshot")
		}
	}
}
