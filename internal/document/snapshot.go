package document

import (
	"context"
	"errors"
	"sync"
)

// ErrSnapshotClosed — снимок документа освобождён.
var ErrSnapshotClosed = errors.New("снимок документа освобождён")

// SnapshotReferences задаёт удерживаемое поколение Storage, DocumentID
// и защищённые ссылки Root/History. Числовые ID без Storage недостаточны.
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

// SnapshotRetainer удерживает физическое поколение на время снимка.
// PinSnapshot принимает ctx и refs, возвращает ненулевой lease либо ошибку;
// полученный lease необходимо освободить после завершения всех потребителей.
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

// FreezeRoot захватывает согласованный снимок doc/root/history под ctx.
// Все объекты должны относиться к одному PageStore; retainer удерживает refs
// вне их mutex. Возвращает RootSnapshot с обязанностью Close либо ошибку
// аргументов, pin, отмены или ErrStale при гонке публикации.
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

// References возвращает копию refs снимка s. Она не продлевает pin;
// использование файлов требует живого снимка или отдельного lease.
func (s *RootSnapshot) References() SnapshotReferences { return s.refs }

// Use вызывает consume с immutable root и копией метаданных s под ctx.
// Close ждёт завершения callback; consume не должен вызывать Close этого s.
// Возвращает ошибку аргументов, ctx, ErrSnapshotClosed либо ошибку consume.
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

// Close ждёт текущие Use и освобождает pin снимка s ровно один раз.
// Возвращает ошибку Release или ErrInvalid для nil; повторный Close даёт nil.
// Метод не удаляет файлы и не заменяет ожидание физического worker.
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
