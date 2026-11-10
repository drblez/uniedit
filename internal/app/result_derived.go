package app

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"time"
)

// desktopDerived закрепляет frozen родителя; только его disk store читается worker.
// Материализация в отдельное поколение позволяет закрыть вкладки независимо.
type desktopDerived struct {
	state     SearchRunState
	status    result.Completeness
	actuality result.Actuality
}

// deriveResultAction принимает literal через общий admitted диалог, не источник.
func (o *desktopOwner) deriveResultAction(ctx context.Context, request qt.ResultsRequest) error {
	c := o.searches
	if c == nil {
		return ErrInvalid
	}
	c.mu.Lock()
	parent := c.sets[request.ID]
	if parent == nil || parent.closing || !parent.writerDone || parent.generation != request.Generation || parent.sequence != request.Sequence || parent.state.Schema == 0 {
		c.mu.Unlock()
		return document.ErrStale
	}
	derived := &desktopDerived{state: parent.state, status: parent.status, actuality: parent.actuality}
	copy, err := parent.request.Snapshot()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	query, accepted, err := o.promptSearchMode(ctx, nil, 9)
	if err != nil || !accepted {
		return err
	}
	defer query.memory.Release()
	ctx, err = o.nextContext(ctx)
	if err != nil {
		return err
	}
	copy.ID = o.operation
	copy.Pattern = query.Pattern
	copy.Regexp = false
	copy.CaseSensitive = true
	copy.WholeWord = false
	o.searchActive.Add(1)
	if err = c.startTask(ctx, copy, nil, derived); err != nil {
		o.searchActive.Add(-1)
	}
	return err
}

// materializeDerived работает в том же ограниченном Bulk writer, но не вызывает
// Resolve/Open/Scanner/DirectoryWalker источников. Все номера/версии берутся из store.
func (c *desktopSearches) materializeDerived(ctx context.Context, set *desktopSearchSet, to *result.Store, toLedger *result.Ledger, journal *SearchRunJournal, directory *worker.RemoteDirectory) (failure error) {
	parent := set.derived.state
	files := make([]*worker.RemoteFile, 5)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		for _, f := range files {
			if f != nil {
				failure = errors.Join(failure, f.Close(cleanup))
			}
		}
	}()
	for i, id := range []uint64{1, 2, 3, 5, 6} {
		f, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: id, Generation: parent.Identity.Generation}, platform.ReadOnly)
		if err != nil {
			return err
		}
		files[i] = f
	}
	from, err := result.OpenAtBoundary(ctx, result.Backends{Metadata: files[0], Payload: files[1], Index: files[2]}, parent.Identity, parent.Boundary.IndexBytes, parent.Boundary.Rows)
	if err != nil {
		return err
	}
	ledger, err := result.OpenLedgerAt(ctx, files[3], files[4], parent.Identity, parent.Ledger)
	if err != nil {
		return err
	}
	for offset := uint64(64); offset < parent.Ledger.Bytes; {
		offset, err = ledger.ReadEntries(ctx, offset, result.MaxBatchRows, func(entry result.LedgerEntry) error { return toLedger.Append(ctx, entry) })
		if err != nil {
			return err
		}
	}
	// Кредит постоянной 14 МиБ базы включает оба bounded Store cache и KMP;
	// длинный pattern получает отдельный фактически измеренный lease.
	admission := func(ctx context.Context, bytes uint64) (func(), error) {
		lease, err := c.measure(ctx, worker.BulkRole, bytes)
		if err != nil {
			return nil, err
		}
		return func() { c.release(lease) }, nil
	}
	batch := make([]result.ResultRow, 0, result.MaxBatchRows)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := to.CommitBatch(ctx, batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	_, _, err = (result.DerivedView{Store: from, Boundary: parent.Boundary, Pattern: set.request.Pattern, Admission: admission}).Scan(ctx, func(_ uint64, row result.ResultRow) error {
		copied, err := result.CopyDerivedRow(ctx, from, to, row)
		if err != nil {
			return err
		}
		batch = append(batch, copied)
		if len(batch) == cap(batch) {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err = flush(); err != nil {
		return err
	}
	state := parent
	state.Identity = to.Identity()
	state.Boundary = to.Boundary()
	state.Ledger = toLedger.Boundary()
	if parent.File != nil {
		checkpoint := *parent.File
		checkpoint.StoreGeneration = state.Identity.Generation
		checkpoint.CommittedStoreOffset = state.Boundary.IndexBytes
		checkpoint.ConfirmedRows = state.Boundary.Rows
		state.File = &checkpoint
	}
	if err = journal.Save(ctx, state); err != nil {
		return err
	}
	if err = directory.SyncCache(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	set.actuality = set.derived.actuality
	c.mu.Unlock()
	return c.publish(ctx, set, &state, set.derived.status)
}
