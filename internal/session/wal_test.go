package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// Малый oracle только тестов; production backend принадлежит State worker.
type walBytes struct {
	data             []byte
	short, panicSync bool
}

func (b *walBytes) Size(context.Context) (uint64, error) { return uint64(len(b.data)), nil }
func (b *walBytes) ReadAt(_ context.Context, data []byte, offset int64) (int, error) {
	return bytes.NewReader(b.data).ReadAt(data, offset)
}
func (b *walBytes) WriteAt(_ context.Context, data []byte, offset int64) (int, error) {
	if offset != int64(len(b.data)) {
		return 0, io.ErrShortWrite
	}
	if b.short {
		b.data = append(b.data, data[:1]...)
		return 1, nil
	}
	b.data = append(b.data, data...)
	return len(data), nil
}
func (b *walBytes) Sync(context.Context) error {
	if b.panicSync {
		panic("контролируемый Sync panic")
	}
	return nil
}
func walTestRef(id uint64) document.PageRef {
	return document.PageRef{ID: id, Checksum: sha256.Sum256([]byte{byte(id)})}
}
func walTestBase() WALBase {
	return WALBase{DocumentID: 1, Generation: 1, Sequence: 1, Revision: 1, Root: walTestRef(1), History: walTestRef(2)}
}
func walTestRecord() WALRecord {
	return WALRecord{Sequence: 2, Revision: 2, BeforeRoot: walTestRef(1), AfterRoot: walTestRef(3), History: walTestRef(4)}
}

func TestWALInterruptedWriterPoisonsWithoutAdvancingDurableSequence(t *testing.T) {
	for _, kind := range []string{"short-write", "next-panic", "sync-panic"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			backend := &walBytes{}
			wal, err := CreateWAL(ctx, backend, walTestBase(), nil)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "short-write":
				backend.short = true
				if err = wal.Append(ctx, walTestRecord(), nil); !errors.Is(err, io.ErrShortWrite) {
					t.Fatal(err)
				}
			case "next-panic":
				func() {
					defer func() {
						if recover() == nil {
							t.Fatal("ожидался panic")
						}
					}()
					_ = wal.Append(ctx, walTestRecord(), func(context.Context) (WALStore, bool, error) { panic("контролируемый producer panic") })
				}()
			case "sync-panic":
				if err = wal.Append(ctx, walTestRecord(), nil); err != nil {
					t.Fatal(err)
				}
				backend.panicSync = true
				func() {
					defer func() {
						if recover() == nil {
							t.Fatal("ожидался panic")
						}
					}()
					_ = wal.Sync(ctx)
				}()
			}
			if status := wal.Snapshot(); !status.Failed || status.DurableSequence != 1 {
				t.Fatal(status)
			}
			if err = wal.Append(ctx, walTestRecord(), nil); !errors.Is(err, ErrWALFailed) {
				t.Fatal("retry после неустановленного исхода", err)
			}
		})
	}
}

func TestJournalRejectsWrongHistoryHeadBeforeWriting(t *testing.T) {
	ctx := context.Background()
	backend := &walBytes{}
	base := walTestBase()
	wal, err := CreateWAL(ctx, backend, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	journal := &Journal{Log: wal}
	p := document.CommitPublication{DocumentID: 1, Before: document.HistorySnapshot{ID: 1, Root: base.Root, Revision: 1}, After: document.HistorySnapshot{ID: 1, Root: walTestRef(3), Revision: 2}, BeforeHistory: walTestRef(99), AfterHistory: walTestRef(4)}
	if err = journal.RecordCommit(ctx, p); !errors.Is(err, document.ErrStale) || wal.Snapshot().Failed || len(backend.data) != walHeaderBytes {
		t.Fatal("чужая history ветка попала в WAL", err, wal.Snapshot())
	}
	p.BeforeHistory = base.History
	if err = journal.RecordCommit(ctx, p); err != nil || wal.Snapshot().CommittedSequence != 2 {
		t.Fatal(err)
	}
}

type walProbe struct {
	active  bool
	commits uint64
}

func (p *walProbe) Begin(context.Context, WALRecord) error {
	if p.active {
		return ErrWALCorrupt
	}
	p.active = true
	return nil
}
func (p *walProbe) Store(context.Context, WALStore) error {
	if !p.active {
		return ErrWALCorrupt
	}
	return nil
}
func (p *walProbe) Commit(context.Context, WALRecord) error {
	if !p.active {
		return ErrWALCorrupt
	}
	p.active = false
	p.commits++
	return nil
}
func (p *walProbe) Abort(context.Context) error { p.active = false; return nil }

func FuzzWALReplayRejectsMalformedFramesWithoutWrites(f *testing.F) {
	backend := &walBytes{}
	wal, err := CreateWAL(context.Background(), backend, walTestBase(), nil)
	if err != nil {
		f.Fatal(err)
	}
	if err = wal.Append(context.Background(), walTestRecord(), nil); err != nil {
		f.Fatal(err)
	}
	f.Add([]byte{})
	f.Add([]byte("UEWL"))
	f.Add(bytes.Clone(backend.data))
	oversized := bytes.Clone(backend.data)
	binary.LittleEndian.PutUint32(oversized[walHeaderBytes+12:walHeaderBytes+16], WALMaxFrameBytes+1)
	f.Add(oversized)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4<<20 {
			t.Skip("только бюджет fuzz harness")
		}
		hash := sha256.Sum256(data)
		reader := &walBytes{data: data}
		sink := &walProbe{}
		result, _ := ReplayWAL(context.Background(), reader, sink)
		if result.CommittedBytes > uint64(len(data)) || sink.active || result.Commits != sink.commits || sha256.Sum256(reader.data) != hash {
			t.Fatal("replay вышел за подтверждённый префикс/изменил вход")
		}
	})
}
