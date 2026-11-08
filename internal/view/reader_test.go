package view

import (
	"bytes"
	"context"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"testing"
)

type projectionBytes []byte

func (b projectionBytes) ReadAt(_ context.Context, p []byte, offset int64) (int, error) {
	return bytes.NewReader(b).ReadAt(p, offset)
}
func TestReadProjectionKeepsMixedEOLAndOriginalNumbers(t *testing.T) {
	text := []byte("A\r\nB\rC\nD")
	request := testRequest()
	raw := RawProjection{PieceID: 1, Length: uint64(len(text)), Encoding: document.UTF8, OriginalLine: LineReference{Number: document.Count{Known: true, Value: 17}, Start: request.Start}}
	page, err := ReadProjection(context.Background(), projectionBytes(text), request, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	for i, f := range page.Fragments {
		got = append(got, f.Text...)
		if f.OriginalLine.Number.Value != 17+uint64(i) {
			t.Fatal("номер неверен", page.Fragments)
		}
	}
	if !bytes.Equal(got, text) || page.More || len(page.Fragments) != 4 {
		t.Fatal(string(got), page.More, len(page.Fragments))
	}
}
func TestReadProjectionLongLineIsPartialWithoutInventedLines(t *testing.T) {
	text := bytes.Repeat([]byte("я"), 100000)
	request := testRequest()
	request.FragmentBytes = 64
	raw := RawProjection{PieceID: 1, Length: uint64(len(text)), Encoding: document.UTF8, OriginalLine: LineReference{Number: document.Count{Known: true, Value: 17}, Start: request.Start}}
	page, err := ReadProjection(context.Background(), projectionBytes(text), request, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !page.More || page.Bytes > uint64(request.PageBytes) || page.WindowMap.Length >= uint64(len(text)) {
		t.Fatal("рабочий бюджет не соблюдён")
	}
	for _, f := range page.Fragments {
		if f.OriginalLine.Number.Value != 17 || len(f.Text) > 64 || !f.ContinuesAfter {
			t.Fatal("искусственный разрыв стал строкой", f)
		}
	}
}
func TestReadProjectionStartsAtUTF16CharacterBoundary(t *testing.T) {
	rawBytes := projectionBytes{0xff, 0xfe, 0x41, 0, 0x3d, 0xd8, 0x42, 0xde, 0x42, 0}
	raw := RawProjection{PieceID: 1, FileStart: 2, Length: 8, Encoding: document.UTF16LE}
	request := testRequest()
	page, err := ReadProjection(context.Background(), rawBytes, request, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(page.Fragments[0].Text) != "A🙂B" {
		t.Fatal(page.Fragments)
	}
	if pos, err := page.Position(5, 2, 3); err != nil || pos.Offset != 6 {
		t.Fatal(pos, err)
	}
}

func TestReadProjectionUTF16AddStoreHasNoRepeatedBOM(t *testing.T) {
	for _, fixture := range []struct {
		encoding document.Encoding
		bytes    projectionBytes
	}{
		{document.UTF16LE, projectionBytes{0x41, 0, 0x3d, 0xd8, 0x42, 0xde}},
		{document.UTF16BE, projectionBytes{0, 0x41, 0xd8, 0x3d, 0xde, 0x42}},
	} {
		request := testRequest()
		page, err := ReadProjection(context.Background(), fixture.bytes, request, RawProjection{PieceID: 1, Length: 6, Encoding: fixture.encoding}, nil)
		if err != nil {
			t.Fatal(fixture.encoding, err)
		}
		if string(page.Fragments[0].Text) != "A🙂" {
			t.Fatal(page.Fragments)
		}
		if end, err := page.Position(5, 2, 3); err != nil || end.Offset != 6 {
			t.Fatal(end, err)
		}
	}
}
