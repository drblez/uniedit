package document

import "context"

// PieceAtUTF8Offset находит piece глобального UTF-8 offset за O(log P), когда
// необходимые subtree aggregates известны. ctx управляет отменой/чтением metadata;
// offset измеряется в UTF-8 bytes, не raw bytes хранилища. Возвращает позицию
// начала piece и UTF-8 смещение внутри него. Для legacy/UTF-16 остаток переводит
// codec. ErrUnknownAggregate требует потокового fallback; выход за root — ErrInvalid.
func (r *Root) PieceAtUTF8Offset(ctx context.Context, offset uint64) (DocPosition, uint64, error) {
	if ctx == nil || r == nil {
		return DocPosition{}, 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return DocPosition{}, 0, err
	}
	if offset == 0 {
		position, err := r.PositionAtStoredOffset(ctx, 0)
		return position, 0, err
	}
	if r.tree.UTF8.Known && offset > r.tree.UTF8.Value {
		return DocPosition{}, 0, ErrInvalid
	}
	// link/ordinal описывают только текущий путь дерева, не полный список pieces.
	link := r.tree
	ordinal := uint64(0)
	for link.Ref.ID != 0 {
		n, err := r.node(ctx, link)
		if err != nil {
			return DocPosition{}, 0, err
		}
		if !n.Left.UTF8.Known {
			return DocPosition{}, 0, ErrUnknownAggregate
		}
		if n.Left.Pieces != 0 && offset <= n.Left.UTF8.Value {
			link = n.Left
			continue
		}
		offset -= n.Left.UTF8.Value
		if !n.Piece.UTF8Bytes.Known {
			return DocPosition{}, 0, ErrUnknownAggregate
		}
		if offset <= n.Piece.UTF8Bytes.Value {
			return DocPosition{RootID: r.ID(), PieceID: PieceID(ordinal + n.Left.Pieces + 1)}, offset, nil
		}
		offset -= n.Piece.UTF8Bytes.Value
		ordinal += n.Left.Pieces + 1
		link = n.Right
	}
	return DocPosition{}, 0, ErrInvalid
}

// StoredOffsetOf — обратный O(log P) перевод логической позиции в сумму raw
// lengths. Он не считает Unicode и не разворачивает дерево в массив pieces.
func (r *Root) StoredOffsetOf(ctx context.Context, position DocPosition) (uint64, error) {
	if ctx == nil || r == nil || position.Validate() != nil || position.RootID != r.ID() {
		return 0, ErrStale
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if r.tree.Pieces == 0 {
		if position.PieceID == 1 && position.Offset == 0 {
			return 0, nil
		}
		return 0, ErrInvalid
	}
	ordinal := uint64(position.PieceID)
	if ordinal > r.tree.Pieces {
		return 0, ErrInvalid
	}
	link := r.tree
	var prefix uint64
	for link.Ref.ID != 0 {
		n, err := r.node(ctx, link)
		if err != nil {
			return 0, err
		}
		if ordinal <= n.Left.Pieces {
			link = n.Left
			continue
		}
		prefix += n.Left.Bytes
		ordinal -= n.Left.Pieces
		if ordinal == 1 {
			if position.Offset > n.Piece.Length {
				return 0, ErrInvalid
			}
			return prefix + position.Offset, nil
		}
		prefix += n.Piece.Length
		ordinal--
		link = n.Right
	}
	return 0, ErrCorruptPage
}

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
