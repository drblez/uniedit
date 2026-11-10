package source

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// MapFileUTF8Range переводит UTF-8 [start,end) полного decoded файла в raw
// SourceRoot range без BOM. ctx отменяет bounded проход, backend/size/format
// закрепляет caller. Возвращает точные scalar границы либо ошибку; версию файла
// caller сверяет до/после, входной текст в памяти не накапливается.
func MapFileUTF8Range(ctx context.Context, backend ReadAtBackend, size uint64, format document.Format, root document.RootID, start, end uint64) (document.DocRange, error) {
	if ctx == nil || backend == nil || root == 0 || start > end {
		return document.DocRange{}, document.ErrInvalid
	}
	preamble, err := Preamble(format)
	if err != nil || size < uint64(len(preamble)) {
		return document.DocRange{}, document.ErrInvalid
	}
	begin := uint64(len(preamble))
	decoder, err := NewPieceDecoder(format.Encoding, begin)
	if err != nil {
		return document.DocRange{}, err
	}
	var span document.DocRange
	var offset uint64
	var a, b bool
	point := func(utf8Offset, raw uint64) {
		if utf8Offset == start {
			span.Start = document.DocPosition{RootID: root, PieceID: 1, Offset: raw - begin}
			a = true
		}
		if utf8Offset == end {
			span.End = document.DocPosition{RootID: root, PieceID: 1, Offset: raw - begin}
			b = true
		}
	}
	point(0, begin)
	var data [64 << 10]byte
	for raw := begin; raw < size && !b; {
		count := min(uint64(len(data)), size-raw)
		n, err := backend.ReadAt(ctx, data[:count], int64(raw))
		if err != nil && !errors.Is(err, io.EOF) {
			return span, err
		}
		if uint64(n) != count {
			return span, io.ErrUnexpectedEOF
		}
		raw += count
		err = decoder.Feed(ctx, data[:count], raw == size, func(value DecodedRune) error {
			point(offset, value.RawStart)
			// Смещение растёт на длину проекции, включая недопустимые единицы.
			next, err := document.Add64(offset, uint64(value.Len()))
			if err != nil {
				return err
			}
			offset = next
			point(offset, value.RawEnd)
			return nil
		})
		if err != nil {
			return span, err
		}
	}
	if !a || !b {
		return document.DocRange{}, document.ErrInvalid
	}
	return span, ctx.Err()
}
