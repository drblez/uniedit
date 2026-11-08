package source

import (
	"context"
	"encoding/binary"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// CheckPieceBoundary читает не более 8 байт из уже проверенного immutable store.
// Полную корректность его кодировки удостоверяет потоковая подготовка базы;
// здесь запрещается разрез кодовой точки перед Splice.
func CheckPieceBoundary(ctx context.Context, reader ReadAtBackend, piece document.Piece, offset uint64) error {
	if ctx == nil || reader == nil || offset > piece.Length || piece.Start > piece.StoreBytes || piece.Length > piece.StoreBytes-piece.Start {
		return ErrInvalidSource
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if offset == 0 || offset == piece.Length {
		return nil
	}
	absolute, err := document.Add64(piece.Start, offset)
	if err != nil {
		return err
	}
	if absolute > math.MaxInt64 {
		return document.ErrOverflow
	}
	switch piece.Encoding {
	case document.UTF8:
		size := min(uint64(4), piece.Length-offset)
		var buffer [4]byte
		n, err := reader.ReadAt(ctx, buffer[:size], int64(absolute))
		if err != nil {
			return err
		}
		if uint64(n) != size {
			return ErrStaleSource
		}
		if !utf8.RuneStart(buffer[0]) || !utf8.FullRune(buffer[:size]) {
			return ErrInvalidEncoding
		}
		r, width := utf8.DecodeRune(buffer[:size])
		if r == utf8.RuneError && width == 1 {
			return ErrInvalidEncoding
		}
		return nil
	case document.UTF16LE, document.UTF16BE:
		if offset%2 != 0 || piece.Start%2 != 0 || piece.Length%2 != 0 {
			return ErrInvalidEncoding
		}
		var buffer [4]byte
		n, err := reader.ReadAt(ctx, buffer[:], int64(absolute-2))
		if err != nil {
			return err
		}
		if n != 4 {
			return ErrStaleSource
		}
		var order binary.ByteOrder = binary.LittleEndian
		if piece.Encoding == document.UTF16BE {
			order = binary.BigEndian
		}
		before, after := order.Uint16(buffer[:2]), order.Uint16(buffer[2:])
		if before >= 0xd800 && before <= 0xdbff || after >= 0xdc00 && after <= 0xdfff {
			return ErrInvalidEncoding
		}
		return nil
	case document.CP1251, document.CP1252, document.KOI8R, document.CP866:
		return nil
	default:
		return ErrInvalidEncoding
	}
}
