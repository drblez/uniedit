package document

import (
	"context"
	"errors"
	"sync"
)

var ErrSnapshotClosed = errors.New("снимок документа освобождён")

type SnapshotReferences struct {
	// Storage различает физические поколения с одинаковыми PageRef/RootID.
	Storage       *PageStore
	DocumentID    DocumentID
	Root, History PageRef
}

// SnapshotLease — логический pin. Владелец дополнительно удерживает физические
// I/O refs до подтверждённого Wait и запрещает GC quarantined поколения.
// Release сам не удаляет файлы и не снимает владение живого worker.
type SnapshotLease interface{ Release() error }
type SnapshotRetainer interface {
	PinSnapshot(context.Context, SnapshotReferences) (SnapshotLease, error)
}

// RootSnapshot удерживает refs, не читает native buffer и не копирует дерево.
// Операции Use/Close выполняются вне Qt-потока; Close ждёт текущий Use, а не
// мешает Document.Snapshot/следующей правке своей отдельной блокировкой.
type RootSnapshot struct {
	mu       sync.RWMutex
	root     *Root
	document DocumentSnapshot
	refs     SnapshotReferences
	lease    SnapshotLease
	closed   bool
}

func FreezeRoot(ctx context.Context, doc *Document, root *Root, history *History, retainer SnapshotRetainer) (snapshot *RootSnapshot, failure error) {
	if ctx == nil || doc == nil || root == nil || history == nil || retainer == nil || root.store != history.store {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state, head := doc.Snapshot(), history.current()
	matches := func(state DocumentSnapshot, head historyState) bool {
		return state.RootID == root.ID() && state.Format == root.Format() && state.HistoryID == head.Snapshot.ID && state.Revision == head.Snapshot.Revision && head.Snapshot.Root == root.Reference()
	}
	if !matches(state, head) {
		return nil, ErrStale
	}
	refs := SnapshotReferences{Storage: root.store, DocumentID: state.ID, Root: root.Reference(), History: head.Ref}
	// Retainer может проверять generation: pin берётся вне Document/History mutex.
	lease, err := retainer.PinSnapshot(ctx, refs)
	if err != nil {
		return nil, err
	}
	if lease == nil {
		return nil, ErrInvalid
	}
	defer func() {
		if snapshot == nil {
			failure = errors.Join(failure, lease.Release())
		}
	}()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	current, currentHead := doc.Snapshot(), history.current()
	if !matches(current, currentHead) || current.ID != state.ID || current.SourceID != state.SourceID || current.Revision != state.Revision || currentHead.Ref != head.Ref {
		return nil, ErrStale
	}
	return &RootSnapshot{root: root, document: state, refs: refs, lease: lease}, nil
}

func (s *RootSnapshot) References() SnapshotReferences { return s.refs }
func (s *RootSnapshot) Use(ctx context.Context, consume func(*Root, DocumentSnapshot) error) error {
	if s == nil || ctx == nil || consume == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ErrSnapshotClosed
	}
	return consume(s.root, s.document)
}
func (s *RootSnapshot) Close() error {
	if s == nil {
		return ErrInvalid
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	lease := s.lease
	s.lease = nil
	s.root = nil
	s.mu.Unlock()
	return lease.Release()
}
