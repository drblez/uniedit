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

// TestReadProjectionKeepsBinaryBytes строит страницу двоичных данных без замены
// байтов: проекция UTF-8 совпадает с исходными байтами, тройки UTF-16 (одиночный
// суррогат, нечётный последний байт) адресуют свои raw-диапазоны.
func TestReadProjectionKeepsBinaryBytes(t *testing.T) {
	for _, fixture := range []struct {
		encoding   document.Encoding
		raw        projectionBytes
		projection string
		positions  [][2]uint64
	}{
		{document.UTF8, projectionBytes{0, 0xff, 0x80, 0x80, 'x', 0x1b, '\n', 0xe2, 0x82}, "\x00\xff\x80\x80x\x1b\n\xe2\x82", [][2]uint64{{1, 1}, {2, 2}, {7, 7}, {8, 8}, {9, 9}}},
		{document.UTF16LE, projectionBytes{0x41, 0, 0, 0xd8, '\n', 0, 0x41}, "A\xed\xa0\x80\n\xe0\x81\x81", [][2]uint64{{1, 2}, {4, 4}, {5, 6}, {8, 7}}},
	} {
		request := testRequest()
		raw := RawProjection{PieceID: 1, Length: uint64(len(fixture.raw)), Encoding: fixture.encoding, OriginalLine: LineReference{Number: document.Count{Known: true, Value: 1}, Start: request.Start}}
		page, err := ReadProjection(context.Background(), fixture.raw, request, raw, nil)
		if err != nil {
			t.Fatal(fixture.encoding, err)
		}
		var got []byte
		for _, f := range page.Fragments {
			got = append(got, f.Text...)
		}
		if string(got) != fixture.projection || page.More {
			t.Fatalf("%s: %x", fixture.encoding, got)
		}
		for _, position := range fixture.positions {
			if pos, err := page.Position(position[0], 2, 3); err != nil || pos.Offset != position[1] {
				t.Fatal(fixture.encoding, position, pos, err)
			}
		}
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
