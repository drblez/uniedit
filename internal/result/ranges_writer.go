package result

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// RangesWriter принимает совпадения push-потоком без массива всей строки.
// До Finish/Abort Store запрещает другую запись blob/Commit; читатели прежнего
// префикса остаются допустимы. Вызывающий обязан завершить владение явно.
type RangesWriter struct {
	// store сериализует физическую запись и единственный текущий builder.
	store *Store
	// buffer содержит один кадр, hash — SHA-256 логической последовательности диапазонов.
	buffer []byte
	hash   hash.Hash
	// ref/count/revision/root относятся к текущему ещё не подтверждённому blob.
	ref      PayloadRef
	count    uint64
	revision document.Revision
	root     document.RootID
	// closed запрещает повторный Append/Finish после завершения или отказа.
	closed bool
}

// StartRanges начинает один bounded push builder на текущем Store offset.
// ctx задаёт отмену; возвращает writer либо ошибку состояния/ресурса. Writer
// удерживает буфер до Finish/Abort; вызов не выполняет Sync или публикацию строки.
func (s *Store) StartRanges(ctx context.Context) (*RangesWriter, error) {
	if s == nil || ctx == nil {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.mutable(); err != nil {
		return nil, err
	}
	if s.activeRanges != nil {
		return nil, ErrInvalid
	}
	if s.writeBuffer == nil {
		s.writeBuffer = make([]byte, 8, payloadFrameBytes+8)
	}
	w := &RangesWriter{store: s, buffer: s.writeBuffer[:8], hash: sha256.New(), ref: PayloadRef{Offset: s.written}}
	s.writeBuffer = nil
	s.activeRanges = w
	return w, nil
}

// endLocked завершает владение только текущего writer, возвращая reusable frame.
func (w *RangesWriter) endLocked(failed bool) {
	if w.closed || w.store.activeRanges != w {
		return
	}
	w.store.failed = w.store.failed || failed
	w.store.activeRanges = nil
	w.store.writeBuffer = w.buffer[:8]
	w.buffer, w.hash = nil, nil
	w.closed = true
}

// flushLocked передаёт полный/последний кадр общему staging buffer Store.
func (w *RangesWriter) flushLocked(ctx context.Context) error {
	if len(w.buffer) == 8 {
		return nil
	}
	binary.LittleEndian.PutUint32(w.buffer[:4], uint32(len(w.buffer)-8))
	binary.LittleEndian.PutUint32(w.buffer[4:8], crc32.Checksum(w.buffer[8:], resultCRC))
	if err := w.store.stagePayload(ctx, w.buffer); err != nil {
		return err
	}
	w.buffer = w.buffer[:8]
	return nil
}

// Append добавляет один проверенный m той же revision/root. ctx управляет I/O
// и отменой. Возвращает ошибку координат/состояния/файлового шага; ошибка текущего
// writer закрывает дальнейшую запись Store, сохраняя прежний Boundary.
func (w *RangesWriter) Append(ctx context.Context, m MatchRange) error {
	if w == nil || w.store == nil || ctx == nil {
		return ErrInvalid
	}
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	if w.closed || w.store.activeRanges != w {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		w.endLocked(true)
		return err
	}
	if validateMatch(m) != nil || w.count == math.MaxUint64/matchRangeBytes || w.count > 0 && (w.revision != m.Revision || w.root != m.Range.Start.RootID) {
		w.endLocked(true)
		return ErrInvalid
	}
	w.revision, w.root = m.Revision, m.Range.Start.RootID
	encoded := encodeMatch(m)
	data := encoded[:]
	_, _ = w.hash.Write(data)
	for len(data) > 0 {
		n := min(cap(w.buffer)-len(w.buffer), len(data))
		w.buffer = append(w.buffer, data[:n]...)
		w.ref.Length += uint64(n)
		data = data[n:]
		if len(w.buffer) == cap(w.buffer) {
			if err := w.flushLocked(ctx); err != nil {
				w.endLocked(true)
				return err
			}
		}
	}
	w.count++
	return nil
}

// Finish завершает blob, возвращает immutable reference/count либо ошибку.
// ctx управляет последним flush; durability строки обеспечивает последующий
// CommitBatch. Пустой builder допустим, но не создаёт ResultRow без совпадений.
func (w *RangesWriter) Finish(ctx context.Context) (RangesRef, error) {
	if w == nil || w.store == nil || ctx == nil {
		return RangesRef{}, ErrInvalid
	}
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	if w.closed || w.store.activeRanges != w {
		return RangesRef{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		w.endLocked(true)
		return RangesRef{}, err
	}
	if err := w.flushLocked(ctx); err != nil {
		w.endLocked(true)
		return RangesRef{}, err
	}
	copy(w.ref.SHA256[:], w.hash.Sum(nil))
	ref := RangesRef{Payload: w.ref, Count: w.count, Revision: w.revision, RootID: w.root}
	w.endLocked(false)
	return ref, nil
}

// Abort идемпотентно закрывает незавершённый writer без I/O/удаления.
// Store сохраняет прежний подтверждённый префикс и запрещает дальнейшие записи;
// самостоятельный повтор не объявляет частичный диапазон полноценной строкой.
func (w *RangesWriter) Abort() {
	if w == nil || w.store == nil {
		return
	}
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	w.endLocked(true)
}
