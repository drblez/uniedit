package document

import "context"

// Provenance заимствует единственный immutable root. Упорядоченные raw base/add
// диапазоны и EOL находятся в его pieces; отдельного массива текста/дерева нет.
// BOM принадлежит Format, base range для текста начинается после BOM.
type Provenance struct{ root *Root }

// RawRange сохраняет логические координаты оригинального piece. Piece — его
// вырезанный raw диапазон в том же store, без изменения ownership/encoding.
type RawRange struct {
	Range DocRange
	Piece Piece
}

// NewProvenance заимствует root с ненулевым ID и корректным Format.
// Возвращает навигатор raw диапазонов либо ErrInvalid; pin не захватывается.
func NewProvenance(root *Root) (*Provenance, error) {
	if root == nil || root.ID() == 0 || root.Format().Validate() != nil {
		return nil, ErrInvalid
	}
	return &Provenance{root: root}, nil
}

// RootID возвращает идентичность заимствованного root навигатора p.
func (p *Provenance) RootID() RootID { return p.root.ID() }

// Format возвращает копию формата заимствованного root навигатора p.
func (p *Provenance) Format() Format { return p.root.Format() }

// WholeRange вычисляет обе позиции полного raw текста root под ctx,
// включая пустой root. Возвращает DocRange либо ошибку аргументов/I/O/отмены;
// BOM хранится отдельно в Format и в диапазон текста не входит.
func (p *Provenance) WholeRange(ctx context.Context) (DocRange, error) {
	if p == nil || p.root == nil || ctx == nil {
		return DocRange{}, ErrInvalid
	}
	first, err := p.root.PositionAtStoredOffset(ctx, 0)
	if err != nil {
		return DocRange{}, err
	}
	last, err := p.root.PositionAtStoredOffset(ctx, p.root.Stats().StoredBytes)
	if err != nil {
		return DocRange{}, err
	}
	return DocRange{Start: first, End: last}, nil
}

// CheckRange проверяет обе координаты до первого callback над текстом.
// boundary доказывает границы кодовых точек, в том числе у пустого диапазона;
// nil разрешён для raw потребителей, не интерпретирующих байты как текст.
func (p *Provenance) CheckRange(ctx context.Context, span DocRange, boundary BoundaryCheck) error {
	if p == nil || p.root == nil || ctx == nil {
		return ErrInvalid
	}
	if span.Start.RootID != p.root.ID() || span.End.RootID != p.root.ID() {
		return ErrStale
	}
	if span.Validate() != nil || span.Start.PieceID > span.End.PieceID {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.root.tree.Pieces == 0 {
		if span.Start.PieceID != 1 || span.End.PieceID != 1 || span.Start.Offset != 0 || span.End.Offset != 0 {
			return ErrInvalid
		}
		return nil
	}
	for _, position := range []DocPosition{span.Start, span.End} {
		piece, err := p.root.PieceAt(ctx, position)
		if err != nil {
			return err
		}
		if boundary != nil {
			if err = boundary(ctx, piece, position.Offset); err != nil {
				return err
			}
		}
	}
	return nil
}

// WalkRange посещает O(log P+K) страниц: поддеревья вне диапазона не читаются.
// Это raw API; границы символов доказывает strict codec при декодировании либо
// BoundaryCheck перед Splice. Ошибка не означает, что callback не получал draft.
func (p *Provenance) WalkRange(ctx context.Context, span DocRange, visit func(RawRange) error) error {
	if p == nil || p.root == nil || ctx == nil || visit == nil {
		return ErrInvalid
	}
	if err := p.CheckRange(ctx, span, nil); err != nil {
		return err
	}
	root := p.root
	var walk func(treeLink, uint64) error
	walk = func(link treeLink, base uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if link.Ref.ID == 0 || base+link.Pieces < uint64(span.Start.PieceID) || base >= uint64(span.End.PieceID) {
			return nil
		}
		node, err := root.node(ctx, link)
		if err != nil {
			return err
		}
		ordinal := PieceID(base + node.Left.Pieces + 1)
		if err = walk(node.Left, base); err != nil {
			return err
		}
		if ordinal >= span.Start.PieceID && ordinal <= span.End.PieceID {
			start, end := uint64(0), node.Piece.Length
			if ordinal == span.Start.PieceID {
				start = span.Start.Offset
			}
			if ordinal == span.End.PieceID {
				end = span.End.Offset
			}
			if start < end {
				piece := node.Piece
				piece.Start += start
				piece.Length = end - start
				if start != 0 || end != node.Piece.Length {
					piece.UTF8Bytes = Count{}
					piece.LineBreaks = Count{}
				}
				raw := RawRange{Range: DocRange{Start: DocPosition{RootID: root.ID(), PieceID: ordinal, Offset: start}, End: DocPosition{RootID: root.ID(), PieceID: ordinal, Offset: end}}, Piece: piece}
				if err = visit(raw); err != nil {
					return err
				}
			}
		}
		return walk(node.Right, uint64(ordinal))
	}
	return walk(root.tree, 0)
}
