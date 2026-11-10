package source

import (
	"context"
	"encoding/binary"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// CheckPieceBoundary читает не более 6 байт из immutable store и запрещает
// перед Splice разрез единицы проекции: корректной последовательности UTF-8 и
// корректной суррогатной пары UTF-16. Позиции рядом с недопустимыми единицами
// остаются границами, поэтому множество границ только расширяется и прежние
// сеансы и WAL проходят проверку.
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
		// Последовательность, накрывающая offset, начинается не раньше 3 байтов до
		// него и кончается не позже 3 байтов после; кусок декодируется отдельно,
		// поэтому окно не выходит за его пределы.
		before, after := min(uint64(3), offset), min(uint64(3), piece.Length-offset)
		var buffer [6]byte
		n, err := reader.ReadAt(ctx, buffer[:before+after], int64(absolute-before))
		if err != nil {
			return err
		}
		if uint64(n) != before+after {
			return ErrStaleSource
		}
		if UnitBoundary(document.UTF8, buffer[:before+after], int(before)) != int(before) {
			return ErrInvalidEncoding
		}
		return nil
	case document.UTF16LE, document.UTF16BE:
		// Нечётная длина допустима только у куска, доходящего до конца хранилища:
		// нечётный последний байт бывает лишь в конце данных.
		if offset%2 != 0 || piece.Start%2 != 0 || piece.Length%2 != 0 && piece.Start+piece.Length != piece.StoreBytes {
			return ErrInvalidEncoding
		}
		// Перед offset в куске всегда есть целая единица, после него — целая
		// единица либо нечётный последний байт, который не бывает младшим суррогатом.
		size := 2 + min(uint64(2), piece.Length-offset)
		var buffer [4]byte
		n, err := reader.ReadAt(ctx, buffer[:size], int64(absolute-2))
		if err != nil {
			return err
		}
		if uint64(n) != size {
			return ErrStaleSource
		}
		if size < 4 {
			return nil
		}
		var order binary.ByteOrder = binary.LittleEndian
		if piece.Encoding == document.UTF16BE {
			order = binary.BigEndian
		}
		// Одиночные суррогаты — самостоятельные единицы проекции; запрещён только
		// разрез корректной пары.
		before, after := order.Uint16(buffer[:2]), order.Uint16(buffer[2:])
		if before >= 0xd800 && before <= 0xdbff && after >= 0xdc00 && after <= 0xdfff {
			return ErrInvalidEncoding
		}
		return nil
	case document.CP1251, document.CP1252, document.KOI8R, document.CP866:
		return nil
	default:
		return ErrInvalidEncoding
	}
}
