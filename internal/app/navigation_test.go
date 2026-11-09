package app

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"strings"
	"testing"
)

// TestLogicalLineMotionCrossesWindowsAndMixedEOL проверяет целые логические
// строки длиннее окна, CRLF/CR/LF и столбец для всех поддержанных codec.
func TestLogicalLineMotionCrossesWindowsAndMixedEOL(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		t.Run(string(encoding), func(t *testing.T) {
			text := "abc\r\ndefgh\r" + strings.Repeat("x", 140<<10) + "\nlast\n"
			e, _ := testEditor(t, encoding, text)
			ctx := context.Background()
			cases := []struct {
				from uint64
				key  uint32
				want uint64
			}{
				{7, 0x01000013, 2}, // Up из второго столбца второй строки.
				{2, 0x01000015, 7},
				{8, 0x01000010, 5},
				{7, 0x01000016, 2}, // PageUp зажимается к первой строке, сохраняя столбец.
				{2, 0x01000017, uint64(len(text))},
				{20, 0x01000010, 11},
				{20, 0x01000011, 11 + 140<<10},
				{uint64(len(text) - 3), 0x01000015, uint64(len(text))},
			}
			for _, c := range cases {
				p, err := e.MapUTF8Range(ctx, c.from, c.from)
				if err != nil {
					t.Fatal(err)
				}
				moved, err := e.lineMotion(ctx, p.Start, c.key)
				if err != nil {
					t.Fatal(err)
				}
				want, err := e.MapUTF8Range(ctx, c.want, c.want)
				if err != nil {
					t.Fatal(err)
				}
				if moved != want.Start {
					t.Fatalf("from %d key %x got %v want %v", c.from, c.key, moved, want.Start)
				}
			}
		})
	}
}
