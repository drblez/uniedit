package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"unicode/utf8"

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

// projectionFixture — исходные байты, их проекция и число недопустимых единиц.
type projectionFixture struct {
	encoding   document.Encoding
	bom        bool
	raw        []byte
	projection string
	invalid    int
}

// bomLen возвращает длину BOM в начале raw.
func (f projectionFixture) bomLen() int {
	if !f.bom {
		return 0
	}
	return len(bomBytes(f.encoding))
}

// projectionFixtures — таблица правила проекции для каждой кодировки, где
// бывают недопустимые единицы.
var projectionFixtures = []projectionFixture{
	{document.UTF8, false, []byte{0xc0, 0x80}, "\xc0\x80", 2},
	{document.UTF8, false, []byte{0xed, 0xa0, 0x80}, "\xed\xa0\x80", 3},
	{document.UTF8, false, []byte{'A', 0xff, 0xd1, 0x8f}, "A\xffя", 1},
	{document.UTF8, false, []byte{'A', 0xf0, 0x9f}, "A\xf0\x9f", 2},
	{document.UTF8, true, []byte{0xef, 0xbb, 0xbf, 0xe2, 0x82, 'B'}, "\xe2\x82B", 2},
	{document.UTF16LE, true, []byte{0xff, 0xfe, 0, 0xd8}, "\xed\xa0\x80", 1},
	{document.UTF16LE, true, []byte{0xff, 0xfe, 0, 0xdc, 0x41, 0}, "\xed\xb0\x80A", 1},
	{document.UTF16LE, true, []byte{0xff, 0xfe, 0, 0xd8, 0x41, 0}, "\xed\xa0\x80A", 1},
	{document.UTF16LE, true, []byte{0xff, 0xfe, 0, 0xd8, 0, 0xd8, 0, 0xdc}, "\xed\xa0\x80\U00010000", 1},
	{document.UTF16LE, true, []byte{0xff, 0xfe, 0x41}, "\xe0\x81\x81", 1},
	{document.UTF16LE, true, []byte{0xff, 0xfe, 0x3d, 0xd8, 0x42}, "\xed\xa0\xbd\xe0\x81\x82", 2},
	{document.UTF16BE, true, []byte{0xfe, 0xff, 0xdf, 0xff, 0}, "\xed\xbf\xbf\xe0\x80\x80", 2},
	{document.UTF16BE, true, []byte{0xfe, 0xff, 0, 0x41, 0xff}, "A\xe0\x83\xbf", 1},
	{document.CP1252, false, []byte{0x41, 0x81, 0x8d, 0x8f, 0x90, 0x9d, 0xe9}, "A\x81\x8d\x8f\x90\x9dé", 5},
	{document.CP1251, false, []byte{0x98, 0xdf}, "\x98Я", 1},
}

// checkProjection сверяет выданные единицы с проекцией: непрерывные raw spans до
// конца raw, UTF8Offset по длине проекции и число недопустимых единиц.
func checkProjection(t *testing.T, spans []DecodedRune, begin, end uint64, projection string, invalid int) {
	t.Helper()
	var text []byte
	count := 0
	next := begin
	for _, span := range spans {
		if span.RawStart != next || span.RawEnd <= span.RawStart || !span.UTF8Offset.Known || span.UTF8Offset.Value != uint64(len(text)) {
			t.Fatal("неверная raw/UTF8 карта", spans)
		}
		if span.Invalid != 0 {
			count++
			if span.Value != utf8.RuneError {
				t.Fatal("недопустимая единица с символом", span)
			}
		}
		text = span.AppendUTF8(text)
		if len(text) != int(span.UTF8Offset.Value)+span.Len() {
			t.Fatal("Len не совпадает с AppendUTF8", span)
		}
		next = span.RawEnd
	}
	if next != end || string(text) != projection || count != invalid {
		t.Fatalf("проекция %x (%d недопустимых, raw до %d), ожидалась %x (%d)", text, count, next, projection, invalid)
	}
}

// checkDecoderCheckpoints подаёт байты фикстуры по одному, восстанавливая
// декодер из Checkpoint после каждого байта, и сверяет проекцию. piece задаёт
// кусок без BOM, декодируемый через NewPieceDecoder.
func checkDecoderCheckpoints(t *testing.T, fixture projectionFixture, piece bool) {
	t.Helper()
	decoder, err := NewDecoder(fixture.encoding, fixture.bom)
	raw, begin := fixture.raw, uint64(fixture.bomLen())
	if piece {
		decoder, err = NewPieceDecoder(fixture.encoding, 0)
		raw, begin = raw[begin:], 0
	}
	if err != nil {
		t.Fatal(err)
	}
	var spans []DecodedRune
	emit := func(value DecodedRune) error { spans = append(spans, value); return nil }
	for _, b := range raw {
		if err = decoder.Feed(context.Background(), []byte{b}, false, emit); err != nil {
			t.Fatal(err)
		}
		if decoder, err = RestoreDecoder(decoder.Checkpoint()); err != nil {
			t.Fatal(err)
		}
	}
	if err = decoder.Feed(context.Background(), nil, true, emit); err != nil {
		t.Fatal(err)
	}
	if _, err = RestoreDecoder(decoder.Checkpoint()); err != nil {
		t.Fatal("завершённое состояние не восстанавливается", err)
	}
	checkProjection(t, spans, begin, uint64(len(raw)), fixture.projection, fixture.invalid)
}

func TestDecoderProjectsInvalidUnits(t *testing.T) {
	for _, fixture := range projectionFixtures {
		t.Run(fmt.Sprintf("%s %x", fixture.encoding, fixture.raw), func(t *testing.T) {
			for step := 1; step <= len(fixture.raw); step++ {
				_, spans, err := decodeFixture(t, fixture.encoding, fixture.bom, fixture.raw, step)
				if err != nil {
					t.Fatal(step, err)
				}
				checkProjection(t, spans, uint64(fixture.bomLen()), uint64(len(fixture.raw)), fixture.projection, fixture.invalid)
			}
			// Побайтная подача с переносом состояния через Checkpoint/RestoreDecoder,
			// в том числе для куска без BOM.
			checkDecoderCheckpoints(t, fixture, false)
			if fixture.encoding == document.UTF16LE || fixture.encoding == document.UTF16BE {
				checkDecoderCheckpoints(t, fixture, true)
			}
		})
	}
	for _, fixture := range []struct {
		encoding document.Encoding
		raw      []byte
	}{
		{document.UTF16LE, []byte{0xfe, 0xff}}, {document.UTF8, []byte("not a BOM")}, {document.UTF16BE, []byte{0xfe}},
	} {
		if _, _, err := decodeFixture(t, fixture.encoding, true, fixture.raw, 1); !errors.Is(err, ErrBOM) {
			t.Fatalf("неверный BOM принят: %s %x %v", fixture.encoding, fixture.raw, err)
		}
	}
}

func TestDecoderAfterUTF16OddTailAcceptsOnlyEnd(t *testing.T) {
	decoder, err := NewPieceDecoder(document.UTF16LE, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = decoder.Feed(context.Background(), []byte{0x41, 0, 0x42}, true, func(DecodedRune) error { return nil }); err != nil {
		t.Fatal(err)
	}
	state := decoder.Checkpoint()
	if state.InputOffset != 3 || state.CarryBytes != 0 || !state.Finished {
		t.Fatal(state)
	}
	state.Finished = false
	if decoder, err = RestoreDecoder(state); err != nil {
		t.Fatal("состояние после нечётного байта отвергнуто", err)
	}
	if err = decoder.Feed(context.Background(), []byte{0}, false, func(DecodedRune) error { return nil }); !errors.Is(err, ErrInvalidEncoding) {
		t.Fatal("данные после нечётного байта приняты", err)
	}
	if decoder, err = RestoreDecoder(state); err != nil {
		t.Fatal(err)
	}
	if err = decoder.Feed(context.Background(), nil, true, func(DecodedRune) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = RestoreDecoder(DecoderState{Encoding: document.UTF16LE, Piece: true, BOMDone: true, InputOffset: 2, Carry: [4]byte{0x41}, CarryBytes: 1, UTF8Offset: document.Count{Known: true}}); !errors.Is(err, ErrInvalidEncoding) {
		t.Fatal("перенос с нечётного offset принят", err)
	}
}

// feedInSteps подаёт text в encoder порциями по step байт, завершает поток и
// возвращает первую ошибку.
func feedInSteps(encoder *Encoder, text []byte, step int, emit func([]byte) error) error {
	for len(text) > 0 {
		n := min(step, len(text))
		if err := encoder.Feed(context.Background(), text[:n], false, emit); err != nil {
			return err
		}
		text = text[n:]
	}
	return encoder.Feed(context.Background(), nil, true, emit)
}

func TestEncoderRestoresProjection(t *testing.T) {
	for _, fixture := range projectionFixtures {
		for _, step := range []int{1, len(fixture.projection)} {
			encoder, err := NewEncoder(fixture.encoding, fixture.bom)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			emit := func(p []byte) error { _, err := out.Write(p); return err }
			if err = feedInSteps(encoder, []byte(fixture.projection), step, emit); err != nil || !bytes.Equal(out.Bytes(), fixture.raw) {
				t.Fatalf("%s: проекция %x восстановлена как %x: %v", fixture.encoding, fixture.projection, out.Bytes(), err)
			}
		}
	}
	for _, fixture := range []struct {
		encoding   document.Encoding
		projection string
	}{
		{document.UTF16LE, "\xff"},
		{document.UTF16LE, "\xed\xa0A"},
		{document.UTF16LE, "\xed\xa0"},
		{document.UTF16LE, "\xed\xa0\x80\x80"},
		{document.UTF16BE, "\xe0\x81\x81A"},
		{document.UTF16BE, "\xe0\x81\x81\xed\xa0\x80"},
		{document.CP1251, "\x81"},
		{document.KOI8R, "\x98"},
		{document.CP1251, "🙂"},
	} {
		for _, step := range []int{1, len(fixture.projection)} {
			encoder, err := NewPieceEncoder(fixture.encoding)
			if err != nil {
				t.Fatal(err)
			}
			if err = feedInSteps(encoder, []byte(fixture.projection), step, func([]byte) error { return nil }); !errors.Is(err, ErrUnrepresentable) {
				t.Fatalf("%s: проекция %x без исходных байтов принята: %v", fixture.encoding, fixture.projection, err)
			}
		}
	}
}

// FuzzDecoderProjection проверяет, что декодер не отказывает ни на каких байтах,
// разрез порции не меняет проекцию, Encoder восстанавливает исходные байты, а
// NextUnit и UnitBoundary совпадают с единицами декодера.
func FuzzDecoderProjection(f *testing.F) {
	encodings := []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866}
	for _, fixture := range projectionFixtures {
		for kind, encoding := range encodings {
			if encoding == fixture.encoding {
				f.Add(uint8(kind), fixture.raw[fixture.bomLen():], uint16(1))
			}
		}
	}
	f.Fuzz(func(t *testing.T, kind uint8, raw []byte, cut uint16) {
		if len(raw) > 16<<10 {
			t.Skip()
		}
		encoding := encodings[int(kind)%len(encodings)]
		ctx := context.Background()
		decoder, err := NewPieceDecoder(encoding, 0)
		if err != nil {
			t.Fatal(err)
		}
		var spans []DecodedRune
		var projection []byte
		if err = decoder.Feed(ctx, raw, true, func(value DecodedRune) error {
			spans = append(spans, value)
			projection = value.AppendUTF8(projection)
			return nil
		}); err != nil {
			t.Fatal("декодер отказал", err)
		}
		invalid := 0
		for _, span := range spans {
			if span.Invalid != 0 {
				invalid++
			}
		}
		checkProjection(t, spans, 0, uint64(len(raw)), string(projection), invalid)
		checkSplitProjection(t, encoding, raw, int(cut)%(len(raw)+1), projection)
		encoder, err := NewPieceEncoder(encoding)
		if err != nil {
			t.Fatal(err)
		}
		var restored []byte
		if err = encoder.Feed(ctx, projection, true, func(data []byte) error { restored = append(restored, data...); return nil }); err != nil || !bytes.Equal(restored, raw) {
			t.Fatalf("Encoder не восстановил %x: %x %v", raw, restored, err)
		}
		checkUnitWalk(t, encoding, projection, spans)
	})
}

// checkSplitProjection декодирует raw двумя порциями с разрезом в split и
// переносом состояния через Checkpoint и сверяет проекцию с цельной.
func checkSplitProjection(t *testing.T, encoding document.Encoding, raw []byte, split int, projection []byte) {
	t.Helper()
	ctx := context.Background()
	decoder, err := NewPieceDecoder(encoding, 0)
	if err != nil {
		t.Fatal(err)
	}
	var parts []byte
	emit := func(value DecodedRune) error { parts = value.AppendUTF8(parts); return nil }
	if err = decoder.Feed(ctx, raw[:split], false, emit); err != nil {
		t.Fatal(err)
	}
	if decoder, err = RestoreDecoder(decoder.Checkpoint()); err != nil {
		t.Fatal(err)
	}
	if err = decoder.Feed(ctx, raw[split:], true, emit); err != nil || !bytes.Equal(parts, projection) {
		t.Fatalf("разрез %d изменил проекцию: %x / %x %v", split, parts, projection, err)
	}
}

// checkUnitWalk сверяет NextUnit и UnitBoundary по проекции с единицами spans,
// выданными декодером.
func checkUnitWalk(t *testing.T, encoding document.Encoding, projection []byte, spans []DecodedRune) {
	t.Helper()
	rest := projection
	for _, span := range spans {
		size, width, err := NextUnit(encoding, rest, true)
		if err != nil || size != span.Len() || width != span.RawEnd-span.RawStart {
			t.Fatalf("NextUnit %x: %d %d %v, ожидалось %d %d", rest, size, width, err, span.Len(), span.RawEnd-span.RawStart)
		}
		rest = rest[size:]
	}
	for _, span := range spans {
		start := int(span.UTF8Offset.Value)
		for n := start; n < start+span.Len(); n++ {
			if got := UnitBoundary(encoding, projection, n); got != start {
				t.Fatalf("UnitBoundary(%x, %d) = %d, ожидалось %d", projection, n, got, start)
			}
		}
	}
	if got := UnitBoundary(encoding, projection, len(projection)); got != len(projection) {
		t.Fatal("конец проекции не граница", got)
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
