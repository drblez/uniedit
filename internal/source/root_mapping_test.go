package source

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestMapRootUTF8RangeStrictCodePointOracle(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		text := "Aя\r\n"
		if encoding == document.CP1252 {
			text = "Aé\r\n"
		}
		if encoding == document.UTF8 || encoding == document.UTF16LE || encoding == document.UTF16BE {
			text = "Aя🙂\r\n"
		}
		snapshot, resolver := serializeFixture(t, encoding, text, document.Format{})
		err := snapshot.Use(context.Background(), func(root *document.Root, _ document.DocumentSnapshot) error {
			p, err := document.NewProvenance(root)
			if err != nil {
				return err
			}
			span, err := p.WholeRange(context.Background())
			if err != nil {
				return err
			}
			boundaries := []uint64{0}
			rawOffsets := []uint64{0}
			for _, r := range text {
				boundaries = append(boundaries, boundaries[len(boundaries)-1]+uint64(utf8.RuneLen(r)))
				width := uint64(1)
				if encoding == document.UTF8 {
					width = uint64(utf8.RuneLen(r))
				}
				if encoding == document.UTF16LE || encoding == document.UTF16BE {
					width = 2
					if r > 0xffff {
						width = 4
					}
				}
				rawOffsets = append(rawOffsets, rawOffsets[len(rawOffsets)-1]+width)
			}
			for a, start := range boundaries {
				for b := a; b < len(boundaries); b++ {
					end := boundaries[b]
					mapped, err := MapRootUTF8Range(context.Background(), p, span, resolver, start, end)
					if err != nil {
						t.Fatal(encoding, start, end, err)
					}
					if mapped.Start.Offset != rawOffsets[a] || mapped.End.Offset != rawOffsets[b] || mapped.Start.RootID != root.ID() || mapped.End.RootID != root.ID() {
						t.Fatal(encoding, start, end, mapped)
					}
					var actual strings.Builder
					if err = ReadRootRunes(context.Background(), p, mapped, resolver, func(value RootRune) error { actual.WriteRune(value.Value); return nil }); err != nil {
						t.Fatal(err)
					}
					if actual.String() != text[start:end] {
						t.Fatal("UTF-8/raw перепутаны", encoding, start, end, actual.String())
					}
				}
			}
			for i := 0; i < len(text); i++ {
				if utf8.RuneStart(text[i]) {
					continue
				}
				if _, err := MapRootUTF8Range(context.Background(), p, span, resolver, uint64(i), uint64(i)); !errors.Is(err, ErrInvalidEncoding) {
					t.Fatal(encoding, i, err)
				}
			}
			if _, err = MapRootUTF8Range(context.Background(), p, span, resolver, 0, uint64(len(text)+1)); !errors.Is(err, document.ErrInvalid) {
				t.Fatal(err)
			}
			stale := span
			stale.Start.RootID++
			if _, err = MapRootUTF8Range(context.Background(), p, stale, resolver, 0, 0); !errors.Is(err, document.ErrStale) {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err = MapRootUTF8Range(ctx, p, span, resolver, 0, 0); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
