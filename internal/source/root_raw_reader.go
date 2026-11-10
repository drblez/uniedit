package source

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// RootRawReader читает логическую конкатенацию original raw pieces без BOM
// документа, декодирования и второй полной копии. Root/Resolver заимствованы
// до конца операции; вызывающий удерживает immutable snapshot.
type RootRawReader struct {
	// Root закрепляет дерево, Resolver открывает только его проверенные stores.
	Root     *document.Root
	Resolver PieceResolver
}

// ReadAt копирует raw bytes в caller-owned data по логическому stored offset.
// ctx управляет I/O/отменой, offset неотрицателен, порция ≤256 КиБ. Возвращает
// число bytes и EOF на конце либо ошибку дерева/store/контекста. Границы rune
// не требуются: reader используется для SHA-256 префикса после restart.
func (r RootRawReader) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if ctx == nil || r.Root == nil || r.Resolver == nil || offset < 0 || len(data) > 256<<10 {
		return 0, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	start := uint64(offset)
	if start > r.Root.Stats().StoredBytes {
		return 0, io.EOF
	}
	count := min(uint64(len(data)), r.Root.Stats().StoredBytes-start)
	if count == 0 {
		if len(data) == 0 {
			return 0, nil
		}
		return 0, io.EOF
	}
	a, err := r.Root.PositionAtStoredOffset(ctx, start)
	if err != nil {
		return 0, err
	}
	b, err := r.Root.PositionAtStoredOffset(ctx, start+count)
	if err != nil {
		return 0, err
	}
	provenance, err := document.NewProvenance(r.Root)
	if err != nil {
		return 0, err
	}
	written := 0
	err = provenance.WalkRange(ctx, document.DocRange{Start: a, End: b}, func(raw document.RawRange) error {
		return r.Resolver.WithPiece(ctx, raw.Piece, func(store *document.ImmutableStore) error {
			if err := checkResolvedPiece(store, raw.Piece); err != nil {
				return err
			}
			for cursor := uint64(0); cursor < raw.Piece.Length; {
				if err := ctx.Err(); err != nil {
					return err
				}
				next := min(uint64(64<<10), raw.Piece.Length-cursor)
				if next > uint64(len(data)-written) {
					return document.ErrInvalid
				}
				n, err := store.ReadAt(ctx, data[written:written+int(next)], int64(raw.Piece.Start+cursor))
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if n != int(next) {
					return io.ErrUnexpectedEOF
				}
				written += n
				cursor += uint64(n)
			}
			return nil
		})
	})
	if err != nil {
		return written, err
	}
	if written != int(count) {
		return written, io.ErrUnexpectedEOF
	}
	if written < len(data) {
		return written, io.EOF
	}
	return written, nil
}
