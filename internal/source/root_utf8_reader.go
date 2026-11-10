package source

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// RootUTF8Reader предоставляет pull-чтение полного immutable root без BOM.
// Владелец удерживает root и resolver до конца чтения; fd не сохраняется между
// Read. Рабочие raw/UTF-8 буферы ограничены 16/64 КиБ, включая смешанные codecs.
type RootUTF8Reader struct {
	ctx         context.Context
	root        *document.Root
	resolver    PieceResolver
	index       document.PieceID
	piece       document.Piece
	offset      uint64
	decoder     *Decoder
	raw         [16 << 10]byte
	decoded     [64 << 10]byte
	first, last int
	failure     error
}

// NewRootUTF8Reader создаёт последовательный reader по root/resolver.
// ctx ограничивает каждое последующее I/O; результат заимствует immutable root,
// ошибка параметров не читает stores. Память reader допускается caller заранее.
func NewRootUTF8Reader(ctx context.Context, root *document.Root, resolver PieceResolver) (*RootUTF8Reader, error) {
	if ctx == nil || root == nil || resolver == nil {
		return nil, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &RootUTF8Reader{ctx: ctx, root: root, resolver: resolver, index: 1}, nil
}

// Read копирует следующий UTF-8 префикс в data; число bytes/EOF следует io.Reader.
// Codec/I/O/отмена становятся terminal ошибкой; середина rune между Read допустима.
func (r *RootUTF8Reader) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	for r.first == r.last {
		if r.failure != nil {
			return 0, r.failure
		}
		if uint64(r.index) > r.root.Stats().Pieces {
			return 0, io.EOF
		}
		if r.decoder == nil {
			piece, err := r.root.PieceAt(r.ctx, document.DocPosition{RootID: r.root.ID(), PieceID: r.index})
			if err != nil {
				r.failure = err
				return 0, err
			}
			r.piece = piece
			r.offset = 0
			r.decoder, err = NewPieceDecoder(piece.Encoding, piece.Start)
			if err != nil {
				r.failure = err
				return 0, err
			}
		}
		count := min(uint64(len(r.raw)), r.piece.Length-r.offset)
		err := r.resolver.WithPiece(r.ctx, r.piece, func(store *document.ImmutableStore) error {
			if err := checkResolvedPiece(store, r.piece); err != nil {
				return err
			}
			n, err := store.ReadAt(r.ctx, r.raw[:count], int64(r.piece.Start+r.offset))
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if uint64(n) != count {
				return io.ErrUnexpectedEOF
			}
			return nil
		})
		if err != nil {
			r.failure = err
			return 0, err
		}
		r.offset += count
		r.first = 0
		r.last = 0
		err = r.decoder.Feed(r.ctx, r.raw[:count], r.offset == r.piece.Length, func(value DecodedRune) error {
			// Длина и байты берутся из проекции: недопустимая единица выдаётся
			// своими байтами, а не U+FFFD.
			n := value.Len()
			if n <= 0 || r.last > len(r.decoded)-n {
				return document.ErrOverflow
			}
			r.last = len(value.AppendUTF8(r.decoded[:r.last]))
			return nil
		})
		if r.offset == r.piece.Length {
			r.index++
			r.decoder = nil
		}
		if err != nil {
			r.failure = err
			return 0, err
		}
	}
	n := copy(data, r.decoded[r.first:r.last])
	r.first += n
	return n, nil
}
