package source

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"testing"
)

type bytesAt []byte

func (b bytesAt) ReadAt(_ context.Context, p []byte, offset int64) (int, error) {
	if offset < 0 || offset > int64(len(b)) {
		return 0, ErrInvalidSource
	}
	return copy(p, b[offset:]), nil
}
func TestBoundaryDoesNotSplitUTF8OrSurrogatePair(t *testing.T) {
	for _, fixture := range []struct {
		encoding  document.Encoding
		raw       []byte
		bad, good uint64
	}{
		{document.UTF8, []byte("A🙂B"), 2, 5},
		{document.UTF16LE, []byte{0x41, 0, 0x3d, 0xd8, 0x42, 0xde, 0x42, 0}, 4, 6},
	} {
		piece := document.Piece{StoreID: 1, Generation: 1, StoreBytes: uint64(len(fixture.raw)), Length: uint64(len(fixture.raw)), Encoding: fixture.encoding, Kind: document.BasePiece}
		if err := CheckPieceBoundary(context.Background(), bytesAt(fixture.raw), piece, fixture.bad); !errors.Is(err, ErrInvalidEncoding) {
			t.Fatal("разрез символа принят", err)
		}
		if err := CheckPieceBoundary(context.Background(), bytesAt(fixture.raw), piece, fixture.good); err != nil {
			t.Fatal("верная граница отклонена", err)
		}
	}
}

// TestBoundaryAcceptsPositionsNextToInvalidUnits проверяет расширенное множество
// границ: рядом с недопустимыми байтами и одиночными суррогатами, у нечётного
// последнего байта UTF-16; разрез корректной единицы по-прежнему запрещён.
func TestBoundaryAcceptsPositionsNextToInvalidUnits(t *testing.T) {
	for _, fixture := range []struct {
		encoding              document.Encoding
		raw                   []byte
		start, length, offset uint64
		want                  error
	}{
		{document.UTF8, []byte("A\xffB\xe2\x82"), 0, 5, 1, nil},
		{document.UTF8, []byte("A\xffB\xe2\x82"), 0, 5, 2, nil},
		{document.UTF8, []byte("A\xffB\xe2\x82"), 0, 5, 4, nil},
		{document.UTF8, []byte("\x80\x80\x80\x80\x80\x80\x80"), 0, 7, 3, nil},
		{document.UTF8, []byte("\xe2\x82\xac"), 0, 3, 1, ErrInvalidEncoding},
		{document.UTF8, []byte("\xe2\x82\xac"), 0, 3, 2, ErrInvalidEncoding},
		{document.UTF8, []byte("\xe2\x82\xacA"), 1, 3, 1, nil},
		{document.UTF8, []byte("\xe2\x82\xac"), 0, 2, 1, nil},
		{document.UTF16LE, []byte{0x41, 0, 0, 0xd8, 0x41, 0}, 0, 6, 2, nil},
		{document.UTF16LE, []byte{0x41, 0, 0, 0xd8, 0x41, 0}, 0, 6, 4, nil},
		{document.UTF16BE, []byte{0, 0x41, 0xdc, 0}, 0, 4, 2, nil},
		{document.UTF16BE, []byte{0xd8, 0, 0xdc, 0}, 0, 4, 2, ErrInvalidEncoding},
		{document.UTF16LE, []byte{0x41, 0, 0, 0xd8, 0x42}, 0, 5, 4, nil},
		{document.UTF16LE, []byte{0x41, 0, 0x42}, 0, 3, 2, nil},
		{document.UTF16LE, []byte{0x41, 0, 0x42}, 0, 3, 1, ErrInvalidEncoding},
		{document.UTF16LE, []byte{0x41, 0, 0x42, 0}, 0, 3, 2, ErrInvalidEncoding},
	} {
		piece := document.Piece{StoreID: 1, Generation: 1, StoreBytes: uint64(len(fixture.raw)), Start: fixture.start, Length: fixture.length, Encoding: fixture.encoding, Kind: document.BasePiece}
		if err := CheckPieceBoundary(context.Background(), bytesAt(fixture.raw), piece, fixture.offset); !errors.Is(err, fixture.want) {
			t.Errorf("%s %x [%d,+%d) offset %d: %v, ожидалось %v", fixture.encoding, fixture.raw, fixture.start, fixture.length, fixture.offset, err, fixture.want)
		}
	}
}
