package source

import (
	"context"
	"errors"
	"io"
	"sync/atomic"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// Один codec принадлежит одной операции; buffers переиспользуются между pieces.
type RootSerializer struct {
	resolver      PieceResolver
	input, output [64 << 10]byte
	busy          atomic.Bool
}

func NewRootSerializer(resolver PieceResolver) (*RootSerializer, error) {
	if resolver == nil {
		return nil, document.ErrInvalid
	}
	return &RootSerializer{resolver: resolver}, nil
}
func (*RootSerializer) Preamble(format document.Format) ([]byte, error) { return Preamble(format) }

// WriteRange сохраняет raw bytes при прежней кодировке, включая смешанные EOL.
// Другая целевая кодировка кодируется строго; ошибка не разрешает публикацию temp.
// Все buffers фиксированы, длина исходного файла/строки в бюджет не входит.
func (c *RootSerializer) WriteRange(ctx context.Context, raw document.RawRange, format document.Format, emit func([]byte) error) error {
	if c == nil || ctx == nil || c.resolver == nil || emit == nil || format.Validate() != nil {
		return document.ErrInvalid
	}
	if !c.busy.CompareAndSwap(false, true) {
		return document.ErrBusy
	}
	defer c.busy.Store(false)
	return c.resolver.WithPiece(ctx, raw.Piece, func(store *document.ImmutableStore) error {
		if err := checkResolvedPiece(store, raw.Piece); err != nil {
			return err
		}
		decoder, err := NewPieceDecoder(raw.Piece.Encoding, raw.Piece.Start)
		if err != nil {
			return err
		}
		input, output := c.input[:], c.output[:]
		used := 0
		flush := func() error {
			if used == 0 {
				return nil
			}
			if err := emit(output[:used]); err != nil {
				return err
			}
			used = 0
			return nil
		}
		decode := func(value DecodedRune) error {
			if raw.Piece.Encoding == format.Encoding {
				return nil
			}
			var scalar [4]byte
			n, err := encodeScalar(format.Encoding, value.Value, &scalar)
			if err != nil {
				return err
			}
			if len(output)-used < n {
				if err = flush(); err != nil {
					return err
				}
			}
			used += copy(output[used:], scalar[:n])
			return nil
		}
		for offset := uint64(0); offset < raw.Piece.Length; {
			if err := ctx.Err(); err != nil {
				return err
			}
			count := min(uint64(len(input)), raw.Piece.Length-offset)
			n, err := store.ReadAt(ctx, input[:count], int64(raw.Piece.Start+offset))
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if uint64(n) != count {
				return io.ErrUnexpectedEOF
			}
			offset += count
			if err = decoder.Feed(ctx, input[:n], offset == raw.Piece.Length, decode); err != nil {
				return err
			}
			if raw.Piece.Encoding == format.Encoding {
				if err = emit(input[:n]); err != nil {
					return err
				}
			}
		}
		return flush()
	})
}
