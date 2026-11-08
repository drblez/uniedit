package source

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// PieceResolver удерживает ровно один immutable store на время callback, сверяет
// его protected descriptor и освобождает своё владение после callback/ошибки.
// Открытие/закрытие и их Cancel/Wait остаются обязанностью I/O owner, не GUI.
type PieceResolver interface {
	WithPiece(context.Context, document.Piece, func(*document.ImmutableStore) error) error
}

type RootRune struct {
	Value rune
	Range document.DocRange
	// Относительно переданного диапазона, а не глобальный raw/native offset.
	RangeUTF8Offset uint64
}

func checkResolvedPiece(store *document.ImmutableStore, piece document.Piece) error {
	if store == nil {
		return document.ErrStale
	}
	descriptor := store.Descriptor()
	if descriptor.ID != piece.StoreID || descriptor.Generation != piece.Generation || descriptor.Bytes != piece.StoreBytes || descriptor.Kind != piece.Kind || descriptor.Encoding != piece.Encoding || descriptor.Seal.ID == 0 {
		return document.ErrStale
	}
	return nil
}

func checkRootRange(ctx context.Context, provenance *document.Provenance, span document.DocRange, resolver PieceResolver) error {
	if ctx == nil || provenance == nil || resolver == nil {
		return document.ErrInvalid
	}
	return provenance.CheckRange(ctx, span, func(ctx context.Context, piece document.Piece, offset uint64) error {
		return resolver.WithPiece(ctx, piece, func(store *document.ImmutableStore) error {
			if err := checkResolvedPiece(store, piece); err != nil {
				return err
			}
			return CheckPieceBoundary(ctx, store, piece, offset)
		})
	})
}

// ReadRootRunes потоково декодирует исходные raw ranges того же root, не создавая
// второго дерева/полного массива отображения. Callback синхронен; его результат
// остаётся draft до успешного завершения всего прохода. Бюджет I/O — 64 КиБ.
func ReadRootRunes(ctx context.Context, provenance *document.Provenance, span document.DocRange, resolver PieceResolver, emit func(RootRune) error) error {
	if ctx == nil || provenance == nil || resolver == nil || emit == nil {
		return document.ErrInvalid
	}
	if err := checkRootRange(ctx, provenance, span, resolver); err != nil {
		return err
	}
	var buffer [64 << 10]byte
	utf8Offset := uint64(0)
	return provenance.WalkRange(ctx, span, func(raw document.RawRange) error {
		return resolver.WithPiece(ctx, raw.Piece, func(store *document.ImmutableStore) error {
			if err := checkResolvedPiece(store, raw.Piece); err != nil {
				return err
			}
			decoder, err := NewPieceDecoder(raw.Piece.Encoding, raw.Piece.Start)
			if err != nil {
				return err
			}
			decoded := func(value DecodedRune) error {
				start := raw.Range.Start
				start.Offset += value.RawStart - raw.Piece.Start
				end := start
				end.Offset += value.RawEnd - value.RawStart
				if err := emit(RootRune{Value: value.Value, Range: document.DocRange{Start: start, End: end}, RangeUTF8Offset: utf8Offset}); err != nil {
					return err
				}
				var err error
				utf8Offset, err = document.Add64(utf8Offset, uint64(utf8.RuneLen(value.Value)))
				return err
			}
			for offset := uint64(0); offset < raw.Piece.Length; {
				if err := ctx.Err(); err != nil {
					return err
				}
				count := min(uint64(len(buffer)), raw.Piece.Length-offset)
				n, err := store.ReadAt(ctx, buffer[:count], int64(raw.Piece.Start+offset))
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if uint64(n) != count {
					return io.ErrUnexpectedEOF
				}
				offset += count
				if err = decoder.Feed(ctx, buffer[:n], offset == raw.Piece.Length, decoded); err != nil {
					return err
				}
			}
			return nil
		})
	})
}
