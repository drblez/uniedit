package session

import (
	"context"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// Journal относится к одной операции одного документа. NewStores отдаёт refs
// новых sealed stores потоково; Undo/Redo используют существующий catalogue.
type Journal struct {
	Log       *WAL
	NewStores func(context.Context) (WALStore, bool, error)
}

// RecordCommit сверяет публикацию p с WAL j и пишет полную транзакцию под
// ctx, потоково получая NewStores. Возвращает ошибку аргументов, версии, I/O
// или ErrCommitUncertain при неоднозначном Commit. Отдельный flusher Sync
// подтверждает durable sequence; успешный Append сам не обещает Sync.
func (j *Journal) RecordCommit(ctx context.Context, p document.CommitPublication) error {
	if j == nil || j.Log == nil || ctx == nil {
		return document.ErrInvalid
	}
	base := j.Log.Base()
	if p.DocumentID != base.DocumentID || p.Before.ID != p.After.ID || p.After.ID == 0 || p.Before.Revision >= p.After.Revision || p.After.Root.ID == 0 || !validRef(p.BeforeHistory) || !validRef(p.AfterHistory) {
		return document.ErrInvalid
	}
	status := j.Log.Snapshot()
	if status.CommitUncertain {
		return document.UncertainCommit(ErrWALFailed)
	}
	if status.CommittedSequence == math.MaxUint64 {
		return document.ErrOverflow
	}
	record := WALRecord{Sequence: status.CommittedSequence + 1, Revision: p.After.Revision, BeforeRoot: p.Before.Root, AfterRoot: p.After.Root, History: p.AfterHistory, HistoryCursor: p.After.Cursor, Group: p.Group}
	err := j.Log.append(ctx, record, j.NewStores, p.BeforeHistory)
	if err != nil && j.Log.Snapshot().CommitUncertain {
		return document.UncertainCommit(err)
	}
	return err
}
