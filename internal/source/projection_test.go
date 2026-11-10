package source

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestNextUnit(t *testing.T) {
	for _, test := range []struct {
		encoding document.Encoding
		text     string
		final    bool
		size     int
		raw      uint64
		err      error
	}{
		{document.UTF8, "", false, 0, 0, nil},
		{document.UTF8, "", true, 0, 0, ErrInvalidEncoding},
		{document.UTF8, "Aя", true, 1, 1, nil},
		{document.UTF8, "яA", true, 2, 2, nil},
		{document.UTF8, "🙂", false, 4, 4, nil},
		{document.UTF8, "\xff", false, 1, 1, nil},
		{document.UTF8, "\xe2\x82", false, 0, 0, nil},
		{document.UTF8, "\xe2\x82", true, 1, 1, nil},
		{document.UTF8, "\xe2\x82A", false, 1, 1, nil},
		{document.UTF8, "\xed\xa0\x80", true, 1, 1, nil},
		{document.UTF16LE, "A", true, 1, 2, nil},
		{document.UTF16LE, "🙂", true, 4, 4, nil},
		{document.UTF16LE, "\xed\xa0\x80A", true, 3, 2, nil},
		{document.UTF16BE, "\xed\xbf\xbf", true, 3, 2, nil},
		{document.UTF16LE, "\xe0\x81\x81", true, 3, 1, nil},
		{document.UTF16LE, "\xed\x9f\xbf", true, 3, 2, nil},
		{document.UTF16LE, "\xe0\xa0\x80", true, 3, 2, nil},
		{document.UTF16LE, "\xed", false, 0, 0, nil},
		{document.UTF16LE, "\xed\xa0", false, 0, 0, nil},
		{document.UTF16BE, "\xe0\x80", false, 0, 0, nil},
		{document.UTF16LE, "\xed\xa0", true, 0, 0, ErrUnrepresentable},
		{document.UTF16LE, "\xe0\x80A", false, 0, 0, ErrUnrepresentable},
		{document.UTF16LE, "\xff", true, 0, 0, ErrUnrepresentable},
		{document.CP1251, "Я", true, 2, 1, nil},
		{document.CP1251, "\x98", true, 1, 1, nil},
		{document.CP1251, "\x81", true, 0, 0, ErrUnrepresentable},
		{document.CP1251, "🙂", true, 0, 0, ErrUnrepresentable},
		{document.CP1252, "\x81A", true, 1, 1, nil},
		{document.CP1252, "€", true, 3, 1, nil},
		{document.KOI8R, "\x81", true, 0, 0, ErrUnrepresentable},
	} {
		size, raw, err := NextUnit(test.encoding, []byte(test.text), test.final)
		if size != test.size || raw != test.raw || !errors.Is(err, test.err) {
			t.Errorf("NextUnit(%s, %x, %v) = %d %d %v, ожидалось %d %d %v", test.encoding, test.text, test.final, size, raw, err, test.size, test.raw, test.err)
		}
	}
}

func TestUnitBoundary(t *testing.T) {
	for _, test := range []struct {
		encoding document.Encoding
		text     string
		want     []int
	}{
		{document.UTF8, "A€B", []int{0, 1, 1, 1, 4, 5}},
		{document.UTF8, "🙂", []int{0, 0, 0, 0, 4}},
		{document.UTF8, "\xe2\x82", []int{0, 1, 2}},
		{document.UTF8, "\x80\x80\x80\x80", []int{0, 1, 2, 3, 4}},
		{document.UTF8, "\xed\xa0\x80", []int{0, 1, 2, 3}},
		{document.UTF16LE, "\xed\xa0\x80A\xe0\x81\x81", []int{0, 0, 0, 3, 4, 4, 4, 7}},
		{document.UTF16BE, "я\xed\xbf\xbf", []int{0, 0, 2, 2, 2, 5}},
		{document.CP1252, "\x81é", []int{0, 1, 1, 3}},
	} {
		for n, want := range test.want {
			if got := UnitBoundary(test.encoding, []byte(test.text), n); got != want {
				t.Errorf("UnitBoundary(%s, %x, %d) = %d, ожидалось %d", test.encoding, test.text, n, got, want)
			}
		}
	}
}

// TestProjectionUnitsOnContinuationSeries проверяет, что серия байтов продолжения
// не останавливает разрез порций и перебор единиц.
func TestProjectionUnitsOnContinuationSeries(t *testing.T) {
	data := bytes.Repeat([]byte{0x80}, 100<<10)
	parts := 0
	for rest := data; len(rest) > 0; parts++ {
		n := UnitBoundary(document.UTF8, rest, min(len(rest), 64<<10))
		if n == 0 {
			t.Fatal("разрез без продвижения", len(data)-len(rest))
		}
		rest = rest[n:]
	}
	if parts != 2 {
		t.Fatal("неверное число порций", parts)
	}
	units := 0
	for rest := data; len(rest) > 0; units++ {
		size, raw, err := NextUnit(document.UTF8, rest, false)
		if err != nil || size != 1 || raw != 1 {
			t.Fatal(len(data)-len(rest), size, raw, err)
		}
		rest = rest[size:]
	}
	if units != len(data) {
		t.Fatal(units)
	}
}

// TestNextUnitTriplesAcrossPortions дочитывает проекцию UTF-16 порциями любой
// длины: тройки и символы, разрезанные порцией, распознаются после дочитывания.
func TestNextUnitTriplesAcrossPortions(t *testing.T) {
	projection := strings.Repeat("A\xed\xa0\x80я\xed\xbf\xbf🙂", 1000) + "\xe0\x81\x81"
	for _, encoding := range []document.Encoding{document.UTF16LE, document.UTF16BE} {
		encoder, err := NewPieceEncoder(encoding)
		if err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err = encoder.Feed(context.Background(), []byte(projection), true, func(data []byte) error { raw = append(raw, data...); return nil }); err != nil {
			t.Fatal(err)
		}
		for portion := 1; portion <= 7; portion++ {
			var pending []byte
			var width uint64
			units := 0
			for offset := 0; offset < len(projection) || len(pending) > 0; {
				final := offset == len(projection)
				size, unit, err := NextUnit(encoding, pending, final)
				if err != nil {
					t.Fatal(portion, offset, err)
				}
				if size == 0 {
					next := min(len(projection), offset+portion)
					pending = append(pending, projection[offset:next]...)
					offset = next
					continue
				}
				width += unit
				units++
				pending = pending[size:]
			}
			if width != uint64(len(raw)) || units != 5*1000+1 {
				t.Fatal(encoding, portion, width, len(raw), units)
			}
		}
	}
}
