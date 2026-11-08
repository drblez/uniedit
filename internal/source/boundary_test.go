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
