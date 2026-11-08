package document

import (
	"context"
	"errors"
	"math"
	"sync"
)

var ErrSequence = errors.New("требуется сверка последовательности native ввода")

type EditOrigin uint32

const (
	KeyboardEdit EditOrigin = iota + 1
	IMEEdit
	PasteEdit
	DeleteEdit
)

type LocalRange struct{ Start, End uint64 }
type EditProposal struct {
	Seq              uint64
	ExpectedRevision Revision
	WindowGeneration uint64
	LocalRange       LocalRange
	GroupID          uint64
	Origin           EditOrigin
}
type EditDelta struct {
	EditProposal
	DocumentID DocumentID
	DocRange   DocRange
	// PayloadRef заполняется только после Seal при подготовке вставки на диске.
	// Полный текст не хранится ни в Delta, ни в контроллере.
	PayloadRef PageRef
}

// RangeMapper обращается только к уже загруженной immutable карте/UTF-8 странице.
// Он проверяет границу символа, synthetic segments и версию; дискового I/O нет.
type RangeMapper interface {
	Range(uint64, uint64, Revision, uint64) (DocRange, error)
}

type DeltaController struct {
	mu                  sync.Mutex
	documentID          DocumentID
	lastSeq, generation uint64
	pending             *EditDelta
	blocked, committing bool
}

func NewDeltaController(id DocumentID) (*DeltaController, error) {
	if id == 0 {
		return nil, ErrInvalid
	}
	return &DeltaController{documentID: id}, nil
}

func (c *DeltaController) Begin(state DocumentSnapshot, mapper RangeMapper, proposal EditProposal) (EditDelta, error) {
	if mapper == nil || state.ID != c.documentID || proposal.Seq == 0 || proposal.GroupID == 0 ||
		proposal.LocalRange.Start > proposal.LocalRange.End || proposal.Origin < KeyboardEdit || proposal.Origin > DeleteEdit {
		return EditDelta{}, ErrInvalid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if state.Mode == Browse {
		return EditDelta{}, ErrReadOnly
	}
	if proposal.ExpectedRevision != state.Revision || proposal.WindowGeneration == 0 || proposal.WindowGeneration < c.generation {
		return EditDelta{}, ErrStale
	}
	if c.blocked {
		return EditDelta{}, ErrSequence
	}
	if c.pending != nil {
		return EditDelta{}, ErrSequence
	}
	c.generation = proposal.WindowGeneration
	if c.lastSeq == math.MaxUint64 || proposal.Seq != c.lastSeq+1 {
		c.blocked = true
		return EditDelta{}, ErrSequence
	}
	// Включая отказ карты, seq уже получен: повтор не является новой правкой.
	c.lastSeq = proposal.Seq
	span, err := mapper.Range(proposal.LocalRange.Start, proposal.LocalRange.End, state.Revision, proposal.WindowGeneration)
	if err != nil {
		c.blocked = true
		return EditDelta{}, err
	}
	if span.Validate() != nil || span.Start.RootID != state.RootID {
		c.blocked = true
		return EditDelta{}, ErrStale
	}
	delta := EditDelta{EditProposal: proposal, DocumentID: state.ID, DocRange: span}
	owned := delta
	c.pending = &owned
	return delta, nil
}

// Reconcile вызывается после восстановления проекции из актуального root и
// получения нового WindowMap. Та же карта не снимает блокировку после ошибки.
func (c *DeltaController) Reconcile(generation, lastNativeSeq uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.committing || generation <= c.generation || lastNativeSeq < c.lastSeq || lastNativeSeq == math.MaxUint64 {
		return ErrStale
	}
	c.generation = generation
	c.lastSeq = lastNativeSeq
	c.pending = nil
	c.blocked = false
	return nil
}

func (c *DeltaController) Reject(delta EditDelta) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.committing || c.pending == nil || *c.pending != delta {
		return ErrStale
	}
	c.pending = nil
	c.blocked = true
	return nil
}

// Commit использует ровно общую транзакцию root/history. ImmutableStore готовится
// рабочими порциями заранее и может быть больше 256 МиБ. I/O вне mutex контроллера.
func (c *DeltaController) Commit(ctx context.Context, delta EditDelta, document *Document, root *Root, history *History, insert *ImmutableStore, boundary BoundaryCheck) (*Root, error) {
	return c.commit(ctx, delta, document, root, history, insert, boundary, nil)
}
func (c *DeltaController) CommitWithJournal(ctx context.Context, delta EditDelta, document *Document, root *Root, history *History, insert *ImmutableStore, boundary BoundaryCheck, journal CommitJournal) (*Root, error) {
	if journal == nil {
		return nil, ErrInvalid
	}
	return c.commit(ctx, delta, document, root, history, insert, boundary, journal)
}
func (c *DeltaController) commit(ctx context.Context, delta EditDelta, document *Document, root *Root, history *History, insert *ImmutableStore, boundary BoundaryCheck, journal CommitJournal) (*Root, error) {
	if ctx == nil || document == nil || root == nil || history == nil {
		return nil, ErrInvalid
	}
	c.mu.Lock()
	if c.committing || c.pending == nil || *c.pending != delta || c.blocked {
		c.mu.Unlock()
		return nil, ErrStale
	}
	c.committing = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.committing = false; c.pending = nil; c.blocked = true; c.mu.Unlock() }()
	state := document.Snapshot()
	if state.ID != delta.DocumentID || state.RootID != delta.DocRange.Start.RootID || state.Revision != delta.ExpectedRevision {
		return nil, ErrStale
	}
	var input PieceStream
	if insert != nil {
		descriptor := insert.Descriptor()
		if descriptor.Kind != AddPiece || descriptor.Encoding != state.Format.Encoding || descriptor.Bytes == 0 || descriptor.Seal.ID == 0 {
			return nil, ErrInvalid
		}
		delta.PayloadRef = descriptor.Seal
		value, err := insert.Piece(0, descriptor.Bytes, Count{}, Count{})
		if err != nil {
			return nil, err
		}
		used := false
		input = PieceStream{Count: 1, Next: func(ctx context.Context) (Piece, error) {
			if err := ctx.Err(); err != nil {
				return Piece{}, err
			}
			if used {
				return Piece{}, ErrInvalid
			}
			used = true
			return value, nil
		}}
	}
	tx, err := PrepareTransaction(ctx, document, root, delta.DocRange, input, state.Format, boundary)
	if err != nil {
		return nil, err
	}
	if err = tx.commit(ctx, document, history, delta.GroupID, journal); err != nil {
		tx.Abort()
		return nil, err
	}
	return tx.Root(), nil
}
