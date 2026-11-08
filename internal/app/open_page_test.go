package app

import (
	"bytes"
	"context"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

type eolBytes []byte

func (b eolBytes) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return bytes.NewReader(b).ReadAt(data, offset)
}
func TestSourcePageEOLAcrossFragmentsAndRawLookahead(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		encoding document.Encoding
		raw      []byte
		parts    []string
		bom, end uint64
		more     bool
		want     document.EOL
	}{
		{name: "fragments", encoding: document.UTF8, raw: []byte("x\r\ny"), parts: []string{"x\r", "\ny"}, end: 4, want: document.CRLF},
		{name: "utf8-lookahead", encoding: document.UTF8, raw: []byte("x\r\ny"), parts: []string{"x\r"}, end: 2, more: true, want: document.CRLF},
		{name: "utf16le-lookahead", encoding: document.UTF16LE, raw: []byte{0xff, 0xfe, 'x', 0, 13, 0, 10, 0}, parts: []string{"x\r"}, bom: 2, end: 4, more: true, want: document.CRLF},
		{name: "utf16be-lookahead", encoding: document.UTF16BE, raw: []byte{0xfe, 0xff, 0, 'x', 0, 13, 0, 10}, parts: []string{"x\r"}, bom: 2, end: 4, more: true, want: document.CRLF},
		{name: "single-cr", encoding: document.UTF8, raw: []byte("x\ry"), parts: []string{"x\r"}, end: 2, more: true, want: document.CR},
		{name: "empty", encoding: document.UTF8, want: document.LF},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			page := view.ViewportPage{More: scenario.more}
			for _, part := range scenario.parts {
				page.Fragments = append(page.Fragments, view.Fragment{Text: []byte(part), Range: document.DocRange{End: document.DocPosition{Offset: scenario.end}}})
			}
			got, err := sourcePageEOL(context.Background(), eolBytes(scenario.raw), page, scenario.encoding, scenario.bom, uint64(len(scenario.raw)))
			if err != nil || got != scenario.want {
				t.Fatal(got, err)
			}
		})
	}
}
