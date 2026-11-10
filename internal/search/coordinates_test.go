package search

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestFileMatchCoordinatesEveryEncoding проверяет raw/UTF-8/rune колонки на
// разных encoded ширинах, включая BOM и UTF-16 surrogate pair.
func TestFileMatchCoordinatesEveryEncoding(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		symbol := "я"
		if encoding == document.CP1252 {
			symbol = "é"
		} else if encoding == document.UTF16LE || encoding == document.UTF16BE {
			symbol = "🙂"
		}
		format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.LF}
		raw := encodedLines(t, format, symbol+"a"+symbol)
		preamble, _ := source.Preamble(format)
		r, _ := utf8.DecodeRuneInString(symbol)
		width, _ := source.EncodedRuneBytes(encoding, r)
		aWidth, _ := source.EncodedRuneBytes(encoding, 'a')
		count := 0
		err := ScanLines(t.Context(), func(emit func([]byte) error) error { return emit(raw) }, format, nil, func(line PreparedLine) error {
			mapper, err := NewLineMapper(line, FileCoordinates{RootID: 4, Format: format, Size: uint64(len(raw))}, 3)
			if err != nil {
				return err
			}
			for i, hit := range []Match{{0, uint64(len(symbol))}, {uint64(len(symbol) + 1), uint64(2*len(symbol) + 1)}} {
				mapped, err := mapper.Map(t.Context(), hit)
				start := uint64(len(preamble))
				if i == 1 {
					start += width + aWidth
				}
				if err != nil || mapped.RawStart != start || mapped.RawEnd != start+width || mapped.UTF8Start != hit.Start || mapped.UTF8End != hit.End || mapped.RuneColumn != uint64(2*i) || mapped.Range.Start.Offset != start-uint64(len(preamble)) {
					t.Fatal(encoding, i, mapped, err)
				}
				count++
			}
			return nil
		})
		if err != nil || count != 2 {
			t.Fatal(encoding, count, err)
		}
	}
}

// TestLineMapperOverlapAndFragmentBoundary проверяет два независимых cursors и
// UTF-8 символ, разрезанный ограниченным внутренним чтением.
func TestLineMapperOverlapAndFragmentBoundary(t *testing.T) {
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	err := ScanLines(t.Context(), func(emit func([]byte) error) error { return emit([]byte("ababa")) }, format, nil, func(line PreparedLine) error {
		mapper, err := NewLineMapper(line, FileCoordinates{RootID: 1, Format: format, Size: 5}, 1)
		if err != nil {
			return err
		}
		for _, hit := range []Match{{0, 3}, {2, 5}} {
			mapped, err := mapper.Map(t.Context(), hit)
			if err != nil || mapped.RawStart != hit.Start || mapped.RawEnd != hit.End {
				t.Fatal(mapped, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("я", 32767) + "🙂" + strings.Repeat("я", 100)
	scratch := lineScratch(t)
	err = ScanLines(t.Context(), func(emit func([]byte) error) error { return emit([]byte(text)) }, format, scratch, func(line PreparedLine) error {
		mapper, err := NewLineMapper(line, FileCoordinates{RootID: 1, Format: format, Size: uint64(len(text))}, 1)
		if err != nil {
			return err
		}
		mapped, err := mapper.Map(t.Context(), Match{65534, 65538})
		if err != nil || mapped.RawStart != 65534 || mapped.RawEnd != 65538 || mapped.RuneColumn != 32767 {
			t.Fatal(mapped, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err = mapper.Map(ctx, Match{65538, 65538}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
