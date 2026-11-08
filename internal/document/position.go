package document

import "context"

// PositionAtStoredOffset адресует сумму исходных raw bytes pieces, а не Qt/native
// UTF-8 координату. Для другой кодировки нужен codec/WindowMap. Поиск O(log P),
// дерево не разворачивается в полный массив. Границу Unicode проверяет consumer.
func (r *Root) PositionAtStoredOffset(ctx context.Context, offset uint64) (DocPosition, error) {
	if ctx == nil || r == nil || offset > r.tree.Bytes {
		return DocPosition{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return DocPosition{}, err
	}
	if r.tree.Pieces == 0 {
		return DocPosition{RootID: r.ID(), PieceID: 1}, nil
	}
	link := r.tree
	ordinal := uint64(0)
	for link.Ref.ID != 0 {
		node, err := r.node(ctx, link)
		if err != nil {
			return DocPosition{}, err
		}
		if offset < node.Left.Bytes {
			link = node.Left
			continue
		}
		offset -= node.Left.Bytes
		if offset <= node.Piece.Length {
			return DocPosition{RootID: r.ID(), PieceID: PieceID(ordinal + node.Left.Pieces + 1), Offset: offset}, nil
		}
		offset -= node.Piece.Length
		ordinal += node.Left.Pieces + 1
		link = node.Right
	}
	return DocPosition{}, ErrCorruptPage
}
