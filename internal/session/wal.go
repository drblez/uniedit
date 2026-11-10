package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"math"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// WAL имеет одного writer owner. statusMu не держится во время файловых calls;
// GUI читает Snapshot независимо от Sync. Ошибка записи запрещает append/retry,
// прежние файлы остаются у владельца до Wait и обследования.
type WAL struct {
	mu       sync.Mutex
	statusMu sync.RWMutex
	backend  document.PageBackend
	clock    WALClock
	base     WALBase
	last     WALRecord
	offset   uint64
	status   WALStatus
}

// CreateWAL пишет заголовок base в пустой backend под ctx и подтверждает
// Sync. clock=nil выбирает системное время. Возвращает WAL с одним writer
// либо ошибку аргументов, I/O/short write/Sync/отмены; файлом владеет caller.
func CreateWAL(ctx context.Context, backend document.PageBackend, base WALBase, clock WALClock) (*WAL, error) {
	if ctx == nil || backend == nil || !base.validate() {
		return nil, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != 0 {
		return nil, document.ErrInvalid
	}
	if clock == nil {
		clock = wallClock{}
	}
	header := encodeWALHeader(base)
	n, err := backend.WriteAt(ctx, header[:], 0)
	if err != nil {
		return nil, err
	}
	if n != len(header) {
		return nil, io.ErrShortWrite
	}
	if err = backend.Sync(ctx); err != nil {
		return nil, err
	}
	return &WAL{backend: backend, clock: clock, base: base, offset: walHeaderBytes, last: WALRecord{Sequence: base.Sequence, Revision: base.Revision, BeforeRoot: base.Root, AfterRoot: base.Root, History: base.History}, status: WALStatus{CommittedSequence: base.Sequence, DurableSequence: base.Sequence, CommittedBytes: walHeaderBytes}}, nil
}

// Snapshot возвращает согласованную копию статуса l без ожидания файлового
// I/O и writer mutex; операция подходит для таймера защиты GUI.
func (l *WAL) Snapshot() WALStatus { l.statusMu.RLock(); defer l.statusMu.RUnlock(); return l.status }

// Base возвращает копию исходного checkpoint l; последний Commit
// и durable sequence следует читать отдельно через Snapshot.
func (l *WAL) Base() WALBase { return l.base }

// poison запрещает дальнейшую запись после частичного либо неоднозначного I/O.
func (l *WAL) poison() { l.statusMu.Lock(); l.status.Failed = true; l.statusMu.Unlock() }

// write пишет порциями до 256 КиБ и отвергает короткую запись без слепого повтора.
func (l *WAL) write(ctx context.Context, data []byte) error {
	if uint64(len(data)) > math.MaxInt64-l.offset {
		return document.ErrOverflow
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		count := min(len(data), 256<<10)
		n, err := l.backend.WriteAt(ctx, data[:count], int64(l.offset))
		if err != nil {
			return err
		}
		if n != count {
			return io.ErrShortWrite
		}
		l.offset += uint64(n)
		data = data[count:]
	}
	return nil
}

// Append пишет Begin/streamed store references/один Commit. Объём транзакции и
// число stores не ограничены размером кадра, writer не собирает их в RAM array.
// DurableSequence продвигает только отдельный успешный Sync.
func (l *WAL) Append(ctx context.Context, record WALRecord, next func(context.Context) (WALStore, bool, error)) error {
	return l.append(ctx, record, next, document.PageRef{})
}

// append сериализует Begin/stores/Commit; частичный исход запрещает запись, отдельный Sync продвигает защиту.
func (l *WAL) append(ctx context.Context, record WALRecord, next func(context.Context) (WALStore, bool, error), beforeHistory document.PageRef) error {
	if l == nil || ctx == nil {
		return document.ErrInvalid
	}
	l.mu.Lock()
	wrote, complete := false, false
	defer func() {
		if wrote && !complete {
			l.poison()
		}
		l.mu.Unlock()
	}()
	if l.Snapshot().Failed {
		return ErrWALFailed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !record.validate() || l.last.Sequence == math.MaxUint64 || record.Sequence != l.last.Sequence+1 || record.Revision <= l.last.Revision || record.BeforeRoot != l.last.AfterRoot {
		return document.ErrStale
	}
	if beforeHistory != (document.PageRef{}) && beforeHistory != l.last.History {
		return document.ErrStale
	}
	started := l.clock.Now()
	body := encodeWALRecord(record)
	frame := makeWALFrame(walBegin, record.Sequence, body[:])
	hash := sha256.New()
	wrote = true
	if err := l.write(ctx, frame); err != nil {
		return err
	}
	_, _ = hash.Write(frame)
	stores := uint64(0)
	if next != nil {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			store, ok, err := next(ctx)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			if !store.validate() || stores == math.MaxUint64 {
				return document.ErrInvalid
			}
			stores++
			payload := encodeWALStore(store)
			frame = makeWALFrame(walStore, record.Sequence, payload[:])
			if err = l.write(ctx, frame); err != nil {
				return err
			}
			_, _ = hash.Write(frame)
		}
	}
	var commit [40]byte
	binary.LittleEndian.PutUint64(commit[:8], stores)
	copy(commit[8:], hash.Sum(nil))
	l.statusMu.Lock()
	l.status.CommitUncertain = true
	l.statusMu.Unlock()
	if err := l.write(ctx, makeWALFrame(walCommit, record.Sequence, commit[:])); err != nil {
		return err
	}
	l.statusMu.Lock()
	if l.status.CommittedSequence == l.status.DurableSequence {
		l.status.PendingSince = started
	}
	l.status.CommittedSequence = record.Sequence
	l.status.CommittedBytes = l.offset
	l.status.CommitUncertain = false
	l.statusMu.Unlock()
	l.last = record
	complete = true
	return nil
}

// Sync подтверждает все принятые транзакции l под ctx и продвигает
// DurableSequence только после успешного backend.Sync. Возвращает ошибку
// аргументов, отмены, ErrWALFailed или Sync; ошибка попытки запрещает запись
// и не выдаёт неподтверждённый исход за защищённый.
func (l *WAL) Sync(ctx context.Context) error {
	if l == nil || ctx == nil {
		return document.ErrInvalid
	}
	l.mu.Lock()
	attempted, complete := false, false
	defer func() {
		if attempted && !complete {
			l.poison()
		}
		l.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	status := l.Snapshot()
	if status.Failed {
		return ErrWALFailed
	}
	if status.CommittedSequence == status.DurableSequence {
		return nil
	}
	attempted = true
	if err := l.backend.Sync(ctx); err != nil {
		return err
	}
	l.statusMu.Lock()
	l.status.DurableSequence = status.CommittedSequence
	l.status.PendingSince = time.Time{}
	l.statusMu.Unlock()
	complete = true
	return nil
}
