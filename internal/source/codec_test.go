package source

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func decodeFixture(t *testing.T, encoding document.Encoding, bom bool, raw []byte, step int) (string, []DecodedRune, error) {
	t.Helper()
	decoder, err := NewDecoder(encoding, bom)
	if err != nil {
		return "", nil, err
	}
	var out []rune
	var spans []DecodedRune
	emit := func(value DecodedRune) error {
		out = append(out, value.Value)
		spans = append(spans, value)
		return nil
	}
	for len(raw) > 0 {
		n := min(step, len(raw))
		err = decoder.Feed(context.Background(), raw[:n], false, emit)
		if err != nil {
			return string(out), spans, err
		}
		raw = raw[n:]
	}
	err = decoder.Feed(context.Background(), nil, true, emit)
	return string(out), spans, err
}

func TestStrictCodecRoundTripAtEveryByteBoundary(t *testing.T) {
	for _, fixture := range []struct {
		encoding document.Encoding
		bom      bool
		raw      []byte
		text     string
	}{
		{document.UTF8, false, []byte("Aя🙂\r\n\ufffd"), "Aя🙂\r\n\ufffd"},
		{document.UTF8, true, []byte{0xef, 0xbb, 0xbf, 'A', 0xd1, 0x8f}, "Aя"},
		{document.UTF16LE, true, []byte{0xff, 0xfe, 0x41, 0, 0x4f, 4, 0x3d, 0xd8, 0x42, 0xde, 13, 0, 10, 0}, "Aя🙂\r\n"},
		{document.UTF16BE, true, []byte{0xfe, 0xff, 0, 0x41, 4, 0x4f, 0xd8, 0x3d, 0xde, 0x42, 0, 13, 0, 10}, "Aя🙂\r\n"},
		{document.CP1251, false, []byte{0x41, 0xdf, 0xff, 13, 10}, "AЯя\r\n"},
		{document.CP1252, false, []byte{0x41, 0x80, 0xe9}, "A€é"},
		{document.KOI8R, false, []byte{0x41, 0xf1, 0xd1}, "AЯя"},
		{document.CP866, false, []byte{0x41, 0x9f, 0xef}, "AЯя"},
	} {
		t.Run(string(fixture.encoding), func(t *testing.T) {
			for step := 1; step <= len(fixture.raw); step++ {
				text, spans, err := decodeFixture(t, fixture.encoding, fixture.bom, fixture.raw, step)
				if err != nil || text != fixture.text {
					t.Fatalf("step %d: %q %v", step, text, err)
				}
				for i, span := range spans {
					if span.RawEnd <= span.RawStart || !span.UTF8Offset.Known || i > 0 && spans[i-1].RawEnd != span.RawStart {
						t.Fatal("неверная raw/UTF8 карта", spans)
					}
				}
			}
			encoder, err := NewEncoder(fixture.encoding, fixture.bom)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			emit := func(p []byte) error { _, err := out.Write(p); return err }
			for _, b := range []byte(fixture.text) {
				if err = encoder.Feed(context.Background(), []byte{b}, false, emit); err != nil {
					t.Fatal(err)
				}
			}
			if err = encoder.Feed(context.Background(), nil, true, emit); err != nil || !bytes.Equal(out.Bytes(), fixture.raw) {
				t.Fatal("roundtrip изменил исходные байты", out.Bytes(), err)
			}
		})
	}
}

func TestInvalidInputIsNotSilentlyReplaced(t *testing.T) {
	for _, fixture := range []struct {
		encoding document.Encoding
		bom      bool
		raw      []byte
	}{
		{document.UTF8, false, []byte{0xc0, 0x80}}, {document.UTF8, false, []byte{0xed, 0xa0, 0x80}}, {document.UTF8, false, []byte{0xf0, 0x9f}},
		{document.UTF16LE, true, []byte{0xff, 0xfe, 0, 0xd8}}, {document.UTF16LE, true, []byte{0xff, 0xfe, 0, 0xdc}},
		{document.UTF16BE, true, []byte{0xfe, 0xff, 0}}, {document.UTF16LE, true, []byte{0xfe, 0xff}},
		{document.UTF8, true, []byte("not a BOM")}, {document.CP1252, false, []byte{0x81}}, {document.CP1251, false, []byte{0x98}},
	} {
		_, _, err := decodeFixture(t, fixture.encoding, fixture.bom, fixture.raw, 1)
		if err == nil {
			t.Fatalf("недопустимый ввод принят: %s %x", fixture.encoding, fixture.raw)
		}
	}
	encoder, err := NewEncoder(document.CP1251, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = encoder.Feed(context.Background(), []byte("🙂"), true, func([]byte) error { return nil }); !errors.Is(err, ErrUnrepresentable) {
		t.Fatal("непредставимый символ заменён", err)
	}
}

func TestPieceDecoderCheckpointPreservesUTF16WithoutFileBOM(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF16LE, document.UTF16BE} {
		encoder, err := NewPieceEncoder(encoding)
		if err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err = encoder.Feed(context.Background(), []byte("Aя🙂\r\n"), true, func(data []byte) error { raw = append(raw, data...); return nil }); err != nil {
			t.Fatal(err)
		}
		decoder, err := NewPieceDecoder(encoding, 0)
		if err != nil {
			t.Fatal(err)
		}
		var text []rune
		for _, b := range raw {
			if err = decoder.Feed(context.Background(), []byte{b}, false, func(value DecodedRune) error { text = append(text, value.Value); return nil }); err != nil {
				t.Fatal(err)
			}
			decoder, err = RestoreDecoder(decoder.Checkpoint())
			if err != nil {
				t.Fatal(err)
			}
		}
		if err = decoder.Feed(context.Background(), nil, true, func(DecodedRune) error { return nil }); err != nil || string(text) != "Aя🙂\r\n" {
			t.Fatal(string(text), err)
		}
		if _, err = NewDecoder(encoding, false); err == nil {
			t.Fatal("открытие файла UTF-16 без BOM разрешено")
		}
		if _, err = NewPieceDecoder(encoding, 1); err == nil {
			t.Fatal("нечётный offset UTF-16 принят")
		}
	}
}

func TestCodecCancellationCheckpointAndCallbackFailure(t *testing.T) {
	decoder, _ := NewDecoder(document.UTF8, false)
	if err := decoder.Feed(context.Background(), []byte{0xf0, 0x9f}, false, func(DecodedRune) error { return nil }); err != nil {
		t.Fatal(err)
	}
	state := decoder.Checkpoint()
	restored, err := RestoreDecoder(state)
	if err != nil {
		t.Fatal(err)
	}
	var text []rune
	if err = restored.Feed(context.Background(), []byte{0x99, 0x82}, true, func(r DecodedRune) error { text = append(text, r.Value); return nil }); err != nil || string(text) != "🙂" {
		t.Fatal(string(text), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	decoder, _ = NewDecoder(document.UTF8, false)
	if err = decoder.Feed(ctx, bytes.Repeat([]byte{'A'}, 64<<10), true, func(DecodedRune) error { t.Fatal("ввод после отмены"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	decoder, _ = NewDecoder(document.UTF8, false)
	cause := errors.New("отказ потребителя")
	if err = decoder.Feed(context.Background(), []byte("abc"), true, func(DecodedRune) error { return cause }); !errors.Is(err, cause) {
		t.Fatal("ошибка потребителя потеряна", err)
	}
}

func TestCodecStopsWithinWorkingChunkAfterCancellation(t *testing.T) {
	decoder, _ := NewDecoder(document.UTF8, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	count := 0
	err := decoder.Feed(ctx, bytes.Repeat([]byte{'A'}, 64<<10), true, func(DecodedRune) error {
		count++
		if count == 100 {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || count > 356 {
		t.Fatal("отмена не проверялась внутри порции", count, err)
	}
}

func TestRestoreCannotSkipUnseenBOM(t *testing.T) {
	decoder, _ := NewDecoder(document.UTF16LE, true)
	state := decoder.Checkpoint()
	state.BOMDone = true
	if _, err := RestoreDecoder(state); err == nil {
		t.Fatal("непрочитанный BOM объявлен подтверждённым")
	}
}
