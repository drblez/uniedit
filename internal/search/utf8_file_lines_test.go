package search

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// lineObservation сохраняет независимую копию данных, заимствованных callback.
type lineObservation struct {
	Number, UTF8Start, RawStart, RawEnd, NextRaw, Bytes uint64
	EOL                                                 document.EOL
	Text                                                string
}

// collectLines превращает borrowed line в проверяемый снимок без scratch ссылок.
func collectLines(t *testing.T, out *[]lineObservation) func(PreparedLine) error {
	t.Helper()
	return func(line PreparedLine) error {
		var text strings.Builder
		if err := line.Stream(t.Context(), func(data []byte) error { _, err := text.Write(data); return err }); err != nil {
			return err
		}
		*out = append(*out, lineObservation{line.Number, line.UTF8Start, line.RawStart, line.RawEnd, line.NextRaw, line.Bytes, line.EOL, text.String()})
		return nil
	}
}

// TestUTF8FileLinesMatchesStrictDecoder сравнивает быстрый путь с независимым
// scalar codec, включая carry, CRLF, BOM, длинные строки и повреждённый префикс.
func TestUTF8FileLinesMatchesStrictDecoder(t *testing.T) {
	inputs := [][]byte{nil, []byte("\n"), []byte("\r"), []byte("\r\n"), []byte("я🙂\r\nx\r\n\ny\rz"), {0xff}, {'x', '\n', 0xe2, 0x82}, {'x', '\r', 0xff}}
	for _, prefix := range []int{lineBufferBytes - 4, lineBufferBytes - 3, lineBufferBytes - 2, lineBufferBytes - 1, lineBufferBytes, lineBufferBytes + 1} {
		for _, tail := range []string{"🙂\r\nя\n", "\r\nя🙂\r", "я🙂", "\n\xff", "🙂\xe2\x82"} {
			inputs = append(inputs, []byte(strings.Repeat("x", prefix)+tail))
		}
	}
	rng := rand.New(rand.NewPCG(19, 71))
	for range 100 {
		var sample strings.Builder
		for range rng.IntN(300) {
			sample.WriteString([]string{"a", "я", "🙂", "\r", "\n", "\r\n", "\x00", "\x80", "\xe2", "\xff"}[rng.IntN(10)])
		}
		inputs = append(inputs, []byte(sample.String()))
	}
	for _, bom := range []bool{false, true} {
		for i, text := range inputs {
			format := document.Format{Encoding: document.UTF8, BOM: bom, InsertionEOL: document.LF}
			raw := append([]byte(nil), text...)
			if bom {
				raw = append([]byte{239, 187, 191}, raw...)
			}
			decoder, err := source.NewDecoder(format.Encoding, bom)
			if err != nil {
				t.Fatal(err)
			}
			var got, want []lineObservation
			observed := make([]byte, 0, len(raw))
			fastErr := scanUTF8FileLines(t.Context(), prefixReader(raw), uint64(len(raw)), decoder.Checkpoint(), 1, lineScratch(t), func(offset uint64, data []byte) error {
				if offset != uint64(len(observed)) {
					t.Fatalf("observer offset %d/%d", offset, len(observed))
				}
				observed = append(observed, data...)
				return nil
			}, collectLines(t, &got))
			slowErr := ScanLines(t.Context(), func(emit func([]byte) error) error { return emit(raw) }, format, lineScratch(t), collectLines(t, &want))
			var fastCodec, slowCodec *source.CodecError
			fastIs, slowIs := errors.As(fastErr, &fastCodec), errors.As(slowErr, &slowCodec)
			if !reflect.DeepEqual(got, want) || (fastErr == nil) != (slowErr == nil) || fastIs != slowIs || fastIs && fastCodec.Offset != slowCodec.Offset {
				t.Fatalf("case=%d BOM=%v fast=%v slow=%v lines=%d/%d", i, bom, fastErr, slowErr, len(got), len(want))
			}
			if fastErr == nil && !bytes.Equal(observed, raw) {
				t.Fatal("observer потерял исходные bytes")
			}
		}
	}
}

// TestUTF8FileLinesResumeAndCancellation проверяет абсолютные координаты при
// старте после durable line и остановку до чтения/сразу после callback.
func TestUTF8FileLinesResumeAndCancellation(t *testing.T) {
	raw := []byte("я\r\n🙂tail\nlast")
	state := source.DecoderState{Encoding: document.UTF8, BOMDone: true, InputOffset: 6, UTF8Offset: document.Count{Known: true, Value: 6}}
	// Первая строка занимает 4 bytes; с offset 6 внутри emoji его последние два
	// байта — байты продолжения, они выдаются как недопустимые единицы проекции.
	var got []lineObservation
	err := scanUTF8FileLines(t.Context(), prefixReader(raw), uint64(len(raw)), state, 2, nil, nil, collectLines(t, &got))
	if err != nil || len(got) != 2 || got[0].RawStart != 6 || got[0].Bytes != 6 || got[0].Text != "\x99\x82tail" {
		t.Fatal(got, err)
	}
	state.InputOffset, state.UTF8Offset.Value = 4, 4
	got = nil
	err = scanUTF8FileLines(t.Context(), prefixReader(raw), uint64(len(raw)), state, 2, nil, nil, collectLines(t, &got))
	if err != nil || len(got) != 2 || got[0].RawStart != 4 || got[0].UTF8Start != 4 || got[0].Number != 2 || got[0].Text != "🙂tail" {
		t.Fatal(got, err)
	}
	for _, before := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		if before {
			cancel()
		}
		err = scanUTF8FileLines(ctx, prefixReader(raw), uint64(len(raw)), state, 2, nil, nil, func(PreparedLine) error { cancel(); return nil })
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

// TestUTF8FileLinesContinuationBytesSpill переносит в scratch строку из серии
// байтов продолжения длиннее рабочего буфера. Ограничение контекстом от
// t.Deadline превращает зацикливание переноса в ошибку теста, а не в общий тайм-аут.
func TestUTF8FileLinesContinuationBytesSpill(t *testing.T) {
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	series := bytes.Repeat([]byte{0x80}, 3*lineBufferBytes+1)
	raw := append(append([]byte(nil), series...), "\nx\xf0\x9f"...)
	var got []lineObservation
	err := scanUTF8FileLines(ctx, prefixReader(raw), uint64(len(raw)), source.DecoderState{Encoding: document.UTF8, BOMDone: true, UTF8Offset: document.Count{Known: true}}, 1, lineScratch(t), nil, collectLines(t, &got))
	if err != nil || len(got) != 2 || got[0].Text != string(series) || got[1].Text != "x\xf0\x9f" || got[1].RawEnd != uint64(len(raw)) {
		t.Fatal(len(got), err)
	}
}

// TestUTF8FileLinesBOMErrorOffset сохраняет CodecError первой несовпавшей BOM
// позиции, включая EOF до третьего byte; общий decoder служит oracle.
func TestUTF8FileLinesBOMErrorOffset(t *testing.T) {
	for _, raw := range [][]byte{nil, {239}, {239, 187}, {239, 187, 'x'}, []byte("ABC")} {
		decoder, err := source.NewDecoder(document.UTF8, true)
		if err != nil {
			t.Fatal(err)
		}
		fast := scanUTF8FileLines(t.Context(), prefixReader(raw), uint64(len(raw)), decoder.Checkpoint(), 1, nil, nil, func(PreparedLine) error { t.Fatal("invalid BOM emitted"); return nil })
		slow := decoder.Feed(t.Context(), raw, true, func(source.DecodedRune) error { t.Fatal("invalid BOM decoded"); return nil })
		var a, b *source.CodecError
		if !errors.Is(fast, source.ErrBOM) || !errors.As(fast, &a) || !errors.As(slow, &b) || a.Offset != b.Offset {
			t.Fatal(raw, fast, slow)
		}
	}
}
