package document

import (
	"context"
	"errors"
)

// ErrBusy — другая публикация документа ещё выполняется.
var ErrBusy = errors.New("другая публикация документа ещё выполняется")

// ErrCommitUncertain — исход Commit требует обследования; повтор запрещён.
var ErrCommitUncertain = errors.New("исход Commit требует обследования; повтор запрещён")

// uncertainCommitError сохраняет причину неоднозначной устойчивой публикации.
type uncertainCommitError struct{ cause error }

// Error возвращает безопасный текст ErrCommitUncertain без деталей cause.
func (e uncertainCommitError) Error() string { return ErrCommitUncertain.Error() }

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (e uncertainCommitError) Unwrap() error { return e.cause }

// Is сообщает, совпадает ли target с ErrCommitUncertain; вложенная причина
// доступна отдельно через Unwrap для errors.Is/As.
func (e uncertainCommitError) Is(target error) bool { return target == ErrCommitUncertain }

// UncertainCommit оборачивает cause как неоднозначный Commit. Возвращаемая
// ошибка распознаётся errors.Is(err, ErrCommitUncertain) и запрещает слепой повтор.
func UncertainCommit(cause error) error { return uncertainCommitError{cause: cause} }

// CommitPublication связывает DocumentID, снимки Before/After и страницы
// BeforeHistory/AfterHistory одной публикации; Group — общая undo-группа.
type CommitPublication struct {
	DocumentID                  DocumentID
	Before, After               HistorySnapshot
	BeforeHistory, AfterHistory PageRef
	Group                       uint64
}

// nil error подтверждает полный Commit. После этой точки Cancel не отменяет
// публикацию metadata. Неизвестный результат возвращает ErrCommitUncertain.
type CommitJournal interface {
	RecordCommit(context.Context, CommitPublication) error
}

// Ненулевой размер сохраняет уникальность адреса активного владельца.
type publicationReservation uint8

// reservePublication резервирует согласованные doc/history в порядке их mutex и запрещает конкурирующий Commit.
func reservePublication(ctx context.Context, doc *Document, history *History, expected Revision, before PageRef) (*publicationReservation, error) {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	history.mu.Lock()
	defer history.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if doc.commitUncertain || history.commitUncertain {
		return nil, ErrCommitUncertain
	}
	if doc.reservation != nil || history.reservation != nil {
		return nil, ErrBusy
	}
	if doc.state.Mode == Browse || doc.readOnly {
		return nil, ErrReadOnly
	}
	if doc.state.RootID != RootID(before.ID) || doc.state.Revision != expected || doc.state.HistoryID != history.state.Snapshot.ID || history.state.Snapshot.Root != before || history.state.Snapshot.Revision != expected {
		return nil, ErrStale
	}
	owner := new(publicationReservation)
	doc.reservation = owner
	history.reservation = owner
	return owner, nil
}

// releasePublication снимает только резервацию указанного owner, сохраняя порядок блокировок.
func releasePublication(doc *Document, history *History, owner *publicationReservation) {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	history.mu.Lock()
	defer history.mu.Unlock()
	if doc.reservation == owner {
		doc.reservation = nil
	}
	if history.reservation == owner {
		history.reservation = nil
	}
}

// recordPublication подтверждает WAL до публикации; после успеха отмена ctx уже не может отменить Commit.
func recordPublication(ctx context.Context, doc *Document, history *History, draft historyDraft, group uint64, journal CommitJournal) (context.Context, error) {
	if journal == nil {
		return ctx, nil
	}
	if err := ctx.Err(); err != nil {
		return ctx, err
	}
	returned := false
	defer func() {
		if !returned {
			markPublicationUncertain(doc, history)
		}
	}()
	err := journal.RecordCommit(ctx, CommitPublication{DocumentID: doc.Snapshot().ID, Before: draft.before.Snapshot, After: draft.after.Snapshot, BeforeHistory: draft.before.Ref, AfterHistory: draft.after.Ref, Group: group})
	returned = true
	if err != nil {
		if errors.Is(err, ErrCommitUncertain) {
			markPublicationUncertain(doc, history)
		}
		return ctx, err
	}
	return context.WithoutCancel(ctx), nil
}

// markPublicationUncertain блокирует правки и помечает защиту ошибочной до обследования durable исхода.
func markPublicationUncertain(doc *Document, history *History) {
	doc.mu.Lock()
	history.mu.Lock()
	doc.commitUncertain = true
	history.commitUncertain = true
	doc.state.Recovery = ProtectionFailed
	history.mu.Unlock()
	doc.mu.Unlock()
}
