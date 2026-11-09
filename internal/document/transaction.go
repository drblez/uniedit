package document

import (
	"context"
	"errors"
	"sync"
)

type Transaction struct {
	mu                            sync.Mutex
	documentID                    DocumentID
	expected                      Revision
	before                        PageRef
	after                         *Root
	committing, finished, aborted bool
}

func PrepareTransaction(ctx context.Context, document *Document, root *Root, span DocRange, input PieceStream, format Format, boundary BoundaryCheck) (*Transaction, error) {
	if ctx == nil || document == nil || root == nil {
		return nil, ErrInvalid
	}
	state := document.Snapshot()
	if state.Mode == Browse || document.IsReadOnly() {
		return nil, ErrReadOnly
	}
	if state.RootID != root.ID() || state.Format != root.Format() {
		return nil, ErrStale
	}
	revision, err := state.Revision.Next()
	if err != nil {
		return nil, err
	}
	next, err := root.Splice(ctx, revision, span, input, format, boundary)
	if err != nil {
		return nil, err
	}
	return &Transaction{documentID: state.ID, expected: state.Revision, before: root.ref, after: next}, nil
}

func (tx *Transaction) Root() *Root { return tx.after }

func (tx *Transaction) Abort() { tx.mu.Lock(); defer tx.mu.Unlock(); tx.aborted = true }

// Commit сначала готовит durable историю, затем одной короткой секцией публикует
// метаданные Document и голову History. Файловых вызовов под их mutex нет.
func (tx *Transaction) Commit(ctx context.Context, document *Document, history *History, group uint64) error {
	return tx.commit(ctx, document, history, group, nil)
}
func (tx *Transaction) CommitWithJournal(ctx context.Context, document *Document, history *History, group uint64, journal CommitJournal) error {
	if journal == nil {
		return ErrInvalid
	}
	return tx.commit(ctx, document, history, group, journal)
}
func (tx *Transaction) commit(ctx context.Context, document *Document, history *History, group uint64, journal CommitJournal) error {
	if tx == nil || ctx == nil || document == nil || history == nil || history.store != tx.after.store {
		return ErrInvalid
	}
	tx.mu.Lock()
	if tx.finished || tx.committing || tx.aborted {
		tx.mu.Unlock()
		return ErrInvalid
	}
	tx.committing = true
	tx.mu.Unlock()
	defer func() { tx.mu.Lock(); tx.committing = false; tx.mu.Unlock() }()
	if document.Snapshot().ID != tx.documentID {
		return ErrInvalid
	}
	owner, err := reservePublication(ctx, document, history, tx.expected, tx.before)
	if err != nil {
		return err
	}
	defer releasePublication(document, history, owner)
	draft, err := history.prepareCommit(ctx, tx.expected, tx.before, tx.after.ref, group)
	tx.mu.Lock()
	if err != nil {
		tx.mu.Unlock()
		return err
	}
	if tx.aborted {
		tx.mu.Unlock()
		return context.Canceled
	}
	tx.mu.Unlock()
	publicationContext, err := recordPublication(ctx, document, history, draft, group, journal)
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if err != nil {
		if errors.Is(err, ErrCommitUncertain) {
			tx.finished = true
		}
		return err
	}
	if journal == nil && tx.aborted {
		return context.Canceled
	}
	if err = publishDocumentHistory(publicationContext, document, history, draft, tx.after, owner); err != nil {
		return err
	}
	tx.finished = true
	return nil
}

func publishDocumentHistory(ctx context.Context, document *Document, history *History, draft historyDraft, next *Root, owner *publicationReservation) error {
	document.mu.Lock()
	defer document.mu.Unlock()
	history.mu.Lock()
	defer history.mu.Unlock()
	if document.reservation != owner || history.reservation != owner {
		return ErrBusy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if document.state.Mode == Browse || document.readOnly {
		return ErrReadOnly
	}
	if history.state.Ref != draft.before.Ref || document.state.RootID != RootID(draft.before.Snapshot.Root.ID) || document.state.Revision != draft.before.Snapshot.Revision || document.state.HistoryID != draft.before.Snapshot.ID {
		return ErrStale
	}
	if draft.after.Snapshot.Root != next.ref {
		return ErrInvalid
	}
	document.state.RootID = next.ID()
	document.state.Revision = draft.after.Snapshot.Revision
	document.state.Format = next.format
	document.state.Dirty = document.savedRoot != next.ID() || document.savedFormat != next.format
	history.state = draft.after
	return nil
}

func UndoDocument(ctx context.Context, document *Document, history *History, expected Revision) error {
	return stepDocument(ctx, document, history, expected, false, nil)
}
func RedoDocument(ctx context.Context, document *Document, history *History, expected Revision) error {
	return stepDocument(ctx, document, history, expected, true, nil)
}
func UndoDocumentWithJournal(ctx context.Context, document *Document, history *History, expected Revision, journal CommitJournal) error {
	if journal == nil {
		return ErrInvalid
	}
	return stepDocument(ctx, document, history, expected, false, journal)
}
func RedoDocumentWithJournal(ctx context.Context, document *Document, history *History, expected Revision, journal CommitJournal) error {
	if journal == nil {
		return ErrInvalid
	}
	return stepDocument(ctx, document, history, expected, true, journal)
}
func stepDocument(ctx context.Context, document *Document, history *History, expected Revision, redo bool, journal CommitJournal) error {
	if ctx == nil || document == nil || history == nil {
		return ErrInvalid
	}
	before := history.Snapshot().Root
	owner, err := reservePublication(ctx, document, history, expected, before)
	if err != nil {
		return err
	}
	defer releasePublication(document, history, owner)
	draft, err := history.prepareStep(ctx, expected, redo)
	if err != nil {
		return err
	}
	root, err := LoadRoot(ctx, history.store, draft.after.Snapshot.Root)
	if err != nil {
		return err
	}
	publicationContext, err := recordPublication(ctx, document, history, draft, 0, journal)
	if err != nil {
		return err
	}
	return publishDocumentHistory(publicationContext, document, history, draft, root, owner)
}

func (r *Root) balance(ctx context.Context, left treeLink, piece Piece, right treeLink) (treeLink, error) {
	if int(left.Height) > int(right.Height)+1 {
		n, err := r.node(ctx, left)
		if err != nil {
			return treeLink{}, err
		}
		if n.Left.Height >= n.Right.Height {
			child, err := r.makeNode(ctx, n.Right, piece, right)
			if err != nil {
				return treeLink{}, err
			}
			return r.makeNode(ctx, n.Left, n.Piece, child)
		}
		pivot, err := r.node(ctx, n.Right)
		if err != nil {
			return treeLink{}, err
		}
		a, err := r.makeNode(ctx, n.Left, n.Piece, pivot.Left)
		if err != nil {
			return treeLink{}, err
		}
		b, err := r.makeNode(ctx, pivot.Right, piece, right)
		if err != nil {
			return treeLink{}, err
		}
		return r.makeNode(ctx, a, pivot.Piece, b)
	}
	if int(right.Height) > int(left.Height)+1 {
		n, err := r.node(ctx, right)
		if err != nil {
			return treeLink{}, err
		}
		if n.Right.Height >= n.Left.Height {
			child, err := r.makeNode(ctx, left, piece, n.Left)
			if err != nil {
				return treeLink{}, err
			}
			return r.makeNode(ctx, child, n.Piece, n.Right)
		}
		pivot, err := r.node(ctx, n.Left)
		if err != nil {
			return treeLink{}, err
		}
		a, err := r.makeNode(ctx, left, piece, pivot.Left)
		if err != nil {
			return treeLink{}, err
		}
		b, err := r.makeNode(ctx, pivot.Right, n.Piece, n.Right)
		if err != nil {
			return treeLink{}, err
		}
		return r.makeNode(ctx, a, pivot.Piece, b)
	}
	return r.makeNode(ctx, left, piece, right)
}

func (r *Root) join(ctx context.Context, left treeLink, piece Piece, right treeLink) (treeLink, error) {
	if int(left.Height) > int(right.Height)+1 {
		n, err := r.node(ctx, left)
		if err != nil {
			return treeLink{}, err
		}
		child, err := r.join(ctx, n.Right, piece, right)
		if err != nil {
			return treeLink{}, err
		}
		return r.balance(ctx, n.Left, n.Piece, child)
	}
	if int(right.Height) > int(left.Height)+1 {
		n, err := r.node(ctx, right)
		if err != nil {
			return treeLink{}, err
		}
		child, err := r.join(ctx, left, piece, n.Left)
		if err != nil {
			return treeLink{}, err
		}
		return r.balance(ctx, child, n.Piece, n.Right)
	}
	return r.makeNode(ctx, left, piece, right)
}

func (r *Root) split(ctx context.Context, tree treeLink, count uint64) (treeLink, treeLink, error) {
	if err := ctx.Err(); err != nil {
		return treeLink{}, treeLink{}, err
	}
	if count == 0 {
		return emptyLink(), tree, nil
	}
	if count == tree.Pieces {
		return tree, emptyLink(), nil
	}
	if count > tree.Pieces {
		return treeLink{}, treeLink{}, ErrInvalid
	}
	n, err := r.node(ctx, tree)
	if err != nil {
		return treeLink{}, treeLink{}, err
	}
	if count <= n.Left.Pieces {
		a, b, err := r.split(ctx, n.Left, count)
		if err != nil {
			return treeLink{}, treeLink{}, err
		}
		right, err := r.join(ctx, b, n.Piece, n.Right)
		return a, right, err
	}
	a, b, err := r.split(ctx, n.Right, count-n.Left.Pieces-1)
	if err != nil {
		return treeLink{}, treeLink{}, err
	}
	left, err := r.join(ctx, n.Left, n.Piece, a)
	return left, b, err
}

func (r *Root) concat(ctx context.Context, left, right treeLink) (treeLink, error) {
	if left.Ref.ID == 0 {
		return right, nil
	}
	if right.Ref.ID == 0 {
		return left, nil
	}
	first, rest, err := r.split(ctx, right, 1)
	if err != nil {
		return treeLink{}, err
	}
	n, err := r.node(ctx, first)
	if err != nil {
		return treeLink{}, err
	}
	return r.join(ctx, left, n.Piece, rest)
}

func (r *Root) splitPosition(ctx context.Context, pos DocPosition, boundary BoundaryCheck) (treeLink, treeLink, error) {
	if pos.RootID != r.ID() {
		return treeLink{}, treeLink{}, ErrStale
	}
	if r.tree.Pieces == 0 {
		if pos.PieceID != 1 || pos.Offset != 0 {
			return treeLink{}, treeLink{}, ErrInvalid
		}
		return emptyLink(), emptyLink(), nil
	}
	piece, err := r.PieceAt(ctx, pos)
	if err != nil {
		return treeLink{}, treeLink{}, err
	}
	if pos.Offset != 0 && pos.Offset != piece.Length {
		if boundary == nil {
			return treeLink{}, treeLink{}, ErrBoundaryUnproven
		}
		if err = boundary(ctx, piece, pos.Offset); err != nil {
			return treeLink{}, treeLink{}, err
		}
	}
	left, rest, err := r.split(ctx, r.tree, uint64(pos.PieceID)-1)
	if err != nil {
		return treeLink{}, treeLink{}, err
	}
	_, right, err := r.split(ctx, rest, 1)
	if err != nil {
		return treeLink{}, treeLink{}, err
	}
	if pos.Offset > 0 {
		prefix := piece
		prefix.Length = pos.Offset
		if prefix.Length != piece.Length {
			prefix.UTF8Bytes = Count{}
			// У уже проверенного UTF-8 raw length равна UTF-8 length. Сохранение
			// точного агрегата предотвращает обход всего префикса на каждую клавишу.
			if piece.Encoding == UTF8 && piece.UTF8Bytes.Known {
				prefix.UTF8Bytes = Count{Known: true, Value: prefix.Length}
			}
			prefix.LineBreaks = Count{}
		}
		left, err = r.join(ctx, left, prefix, emptyLink())
		if err != nil {
			return treeLink{}, treeLink{}, err
		}
	}
	if pos.Offset < piece.Length {
		suffix := piece
		suffix.Start += pos.Offset
		suffix.Length -= pos.Offset
		if suffix.Length != piece.Length {
			suffix.UTF8Bytes = Count{}
			if piece.Encoding == UTF8 && piece.UTF8Bytes.Known {
				suffix.UTF8Bytes = Count{Known: true, Value: suffix.Length}
			}
			suffix.LineBreaks = Count{}
		}
		right, err = r.join(ctx, emptyLink(), suffix, right)
		if err != nil {
			return treeLink{}, treeLink{}, err
		}
	}
	return left, right, nil
}

// Splice готовит immutable root. Он не публикуется в Document/History до Commit.
// Балансировка изменяет O(log P) страниц, вставляемый поток строится за O(K).
// Невошедшие в root прежние страницы удерживает append-only store для истории.
func (r *Root) Splice(ctx context.Context, revision Revision, span DocRange, input PieceStream, format Format, boundary BoundaryCheck) (*Root, error) {
	if ctx == nil || revision == 0 || span.Validate() != nil || format.Validate() != nil || input.Count != 0 && input.Next == nil {
		return nil, ErrInvalid
	}
	if span.Start.RootID != r.ID() || span.End.RootID != r.ID() {
		return nil, ErrStale
	}
	if span.Start.PieceID > span.End.PieceID || span.Start.PieceID == span.End.PieceID && span.Start.Offset > span.End.Offset {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	left, _, err := r.splitPosition(ctx, span.Start, boundary)
	if err != nil {
		return nil, err
	}
	_, right, err := r.splitPosition(ctx, span.End, boundary)
	if err != nil {
		return nil, err
	}
	inserted, err := r.build(ctx, input.Count, input.Next)
	if err != nil {
		return nil, err
	}
	joined, err := r.concat(ctx, left, inserted)
	if err != nil {
		return nil, err
	}
	joined, err = r.concat(ctx, joined, right)
	if err != nil {
		return nil, err
	}
	next := &Root{store: r.store, tree: joined, revision: revision, format: format}
	return next.seal(ctx)
}
