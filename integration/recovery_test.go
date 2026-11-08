//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
)

func recoveryRef(id uint64) document.PageRef {
	return document.PageRef{ID: id, Checksum: sha256.Sum256([]byte{byte(id)})}
}

type replayProbe struct {
	draft                   bool
	stores, commits, aborts int
	last                    session.WALRecord
}

func (p *replayProbe) Begin(_ context.Context, r session.WALRecord) error {
	if p.draft {
		return errors.New("перекрытие draft")
	}
	p.draft = true
	return nil
}
func (p *replayProbe) Store(_ context.Context, r session.WALStore) error {
	if !p.draft {
		return errors.New("store без Begin")
	}
	p.stores++
	return nil
}
func (p *replayProbe) Commit(_ context.Context, r session.WALRecord) error {
	if !p.draft {
		return errors.New("Commit без Begin")
	}
	p.draft = false
	p.commits++
	p.last = r
	return nil
}
func (p *replayProbe) Abort(context.Context) error { p.draft = false; p.aborts++; return nil }

type recoveryClock struct{ now time.Time }

func (c *recoveryClock) Now() time.Time { return c.now }

func TestRecoveryWALOnlyCompleteCommitsAndSyncAdvanceDurableSeq(t *testing.T) {
	ctx := context.Background()
	backend := newEditorPages(t)
	clock := &recoveryClock{now: time.Unix(100, 0)}
	base := session.WALBase{DocumentID: 1, Generation: 1, Sequence: 1, Revision: 1, Root: recoveryRef(1), History: recoveryRef(2)}
	wal, err := session.CreateWAL(ctx, backend, base, clock)
	if err != nil {
		t.Fatal(err)
	}
	first := session.WALRecord{Sequence: 2, Revision: 2, BeforeRoot: base.Root, AfterRoot: recoveryRef(3), History: recoveryRef(4), Group: 7, HistoryCursor: 4}
	stores := 0
	err = wal.Append(ctx, first, func(context.Context) (session.WALStore, bool, error) {
		stores++
		if stores > 1000 {
			return session.WALStore{}, false, nil
		}
		return session.WALStore{ID: uint64(stores), Generation: 1, Kind: document.AddPiece, Seal: recoveryRef(uint64(stores + 10))}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if status := wal.Snapshot(); status.CommittedSequence != 2 || status.DurableSequence != 1 || status.PendingSince != clock.now {
		t.Fatal(status)
	}
	if err = wal.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	firstEnd := wal.Snapshot().CommittedBytes
	second := session.WALRecord{Sequence: 3, Revision: 3, BeforeRoot: first.AfterRoot, AfterRoot: recoveryRef(5), History: recoveryRef(6), Group: 8}
	clock.now = clock.now.Add(time.Second)
	if err = wal.Append(ctx, second, nil); err != nil {
		t.Fatal(err)
	}
	all, err := os.ReadFile(backend.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	// Проверяются все byte cuts в последней транзакции. Первый Commit остаётся
	// подтверждённым префиксом, незавершённый второй не попадает в active state.
	for cut := firstEnd; cut < uint64(len(all)); cut++ {
		partial := newEditorPages(t)
		if _, err = partial.file.WriteAt(all[:cut], 0); err != nil {
			t.Fatal(err)
		}
		sink := &replayProbe{}
		result, replayErr := session.ReplayWAL(ctx, partial, sink)
		if replayErr != nil && !errors.Is(replayErr, session.ErrWALTruncated) {
			t.Fatal(cut, replayErr)
		}
		if result.Last.Sequence != 2 || sink.commits != 1 || sink.draft || sink.last != first {
			t.Fatal(cut, result, sink)
		}
	}
	sink := &replayProbe{}
	result, err := session.ReplayWAL(ctx, backend, sink)
	if err != nil || result.Last != second || sink.commits != 2 || sink.stores != 1000 {
		t.Fatal(result, sink, err)
	}
	// Replay читает, но не переписывает WAL/пользовательский источник.
	after, err := os.ReadFile(backend.file.Name())
	if err != nil || sha256.Sum256(after) != sha256.Sum256(all) {
		t.Fatal("replay изменил WAL", err)
	}
}

func TestRecoveryWALCorruptMiddleUnknownSchemaAndFailedSyncStaySafe(t *testing.T) {
	ctx := context.Background()
	backend := newEditorPages(t)
	base := session.WALBase{DocumentID: 1, Generation: 1, Sequence: 1, Revision: 1, Root: recoveryRef(1), History: recoveryRef(2)}
	wal, err := session.CreateWAL(ctx, backend, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := session.WALRecord{Sequence: 2, Revision: 2, BeforeRoot: base.Root, AfterRoot: recoveryRef(3), History: recoveryRef(4)}
	if err = wal.Append(ctx, first, nil); err != nil {
		t.Fatal(err)
	}
	if err = wal.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	firstEnd := wal.Snapshot().CommittedBytes
	second := session.WALRecord{Sequence: 3, Revision: 3, BeforeRoot: first.AfterRoot, AfterRoot: recoveryRef(5), History: recoveryRef(6)}
	if err = wal.Append(ctx, second, nil); err != nil {
		t.Fatal(err)
	}
	backend.failSync = true
	if err = wal.Sync(ctx); err == nil {
		t.Fatal("ошибка Sync скрыта")
	}
	if status := wal.Snapshot(); status.DurableSequence != 2 || !status.Failed {
		t.Fatal(status)
	}
	if err = wal.Append(ctx, second, nil); !errors.Is(err, session.ErrWALFailed) {
		t.Fatal(err)
	}
	all, err := os.ReadFile(backend.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		at     uint64
		want   error
		prefix uint64
	}{
		{firstEnd + 32, session.ErrWALCorrupt, 2},
		{4, session.ErrWALSchema, 0},
		{128 + 12, session.ErrWALCorrupt, 1},
	} {
		copy := append([]byte(nil), all...)
		copy[test.at] ^= 0x40
		file := newEditorPages(t)
		if _, err = file.file.WriteAt(copy, 0); err != nil {
			t.Fatal(err)
		}
		sink := &replayProbe{}
		result, replayErr := session.ReplayWAL(ctx, file, sink)
		if !errors.Is(replayErr, test.want) || result.Last.Sequence != test.prefix || sink.draft {
			t.Fatal(test.at, result, replayErr, sink)
		}
	}
}
