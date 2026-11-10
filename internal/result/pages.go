package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// cacheBatch удерживает собственные bytes с точной ёмкостью; большой исходный
// cap рабочего буфера не закрепляется невидимо за короткой строкой.
func (s *Store) cacheBatch(ordinal uint64, data []byte) {
	if element := s.cache[ordinal]; element != nil {
		s.lru.MoveToFront(element)
		return
	}
	cost := uint64(len(data)) + 256
	for s.cacheBytes+cost > CacheBudget && s.lru.Len() > 0 {
		last := s.lru.Back()
		cached := last.Value.(cachedBatch)
		s.cacheBytes -= uint64(cap(cached.data)) + 256
		delete(s.cache, cached.ordinal)
		s.lru.Remove(last)
	}
	owned := make([]byte, len(data))
	copy(owned, data)
	s.cache[ordinal] = s.lru.PushFront(cachedBatch{ordinal: ordinal, data: owned})
	s.cacheBytes += uint64(cap(owned)) + 256
}

// readCommit читает ровно одну фиксированную запись индекса, без массива всех пакетов.
func (s *Store) readCommit(ctx context.Context, ordinal uint64) (batchBoundary, error) {
	if ordinal >= s.batches || ordinal > (math.MaxInt64-headerBytes)/commitBytes {
		return batchBoundary{}, ErrInvalid
	}
	var data [commitBytes]byte
	if err := readExact(ctx, s.files.Index, data[:], headerBytes+ordinal*commitBytes); err != nil {
		return batchBoundary{}, err
	}
	return decodeCommit(data[:])
}

// decodeRows проверяет CRC и структуру каждой строки до выдачи страницы.
func decodeRows(data []byte, batch batchBoundary) ([]ResultRow, error) {
	if uint64(len(data)) != batch.metadataLength || sha256.Sum256(data) != batch.metadataSHA {
		return nil, ErrCorrupt
	}
	rows := make([]ResultRow, 0, int(batch.rows))
	matches := uint64(0)
	for len(data) > 0 {
		if len(data) < 8 || uint64(len(rows)) >= batch.rows {
			return nil, ErrCorrupt
		}
		size := binary.LittleEndian.Uint32(data[:4])
		checksum := binary.LittleEndian.Uint32(data[4:8])
		data = data[8:]
		if size == 0 || size > uint32(len(data)) || crc32.Checksum(data[:size], resultCRC) != checksum {
			return nil, ErrCorrupt
		}
		row, err := decodeRow(data[:size])
		if err != nil || validateRow(row, batch.payloadEnd) != nil || row.MatchRangesRef.Count > math.MaxUint64-matches {
			return nil, ErrCorrupt
		}
		matches += row.MatchRangesRef.Count
		rows = append(rows, row)
		data = data[size:]
	}
	if uint64(len(rows)) != batch.rows || matches != batch.matches {
		return nil, ErrCorrupt
	}
	return rows, nil
}

// readBatch вызывается под mu, поэтому LRU не конкурирует с eviction/append.
func (s *Store) readBatch(ctx context.Context, ordinal uint64, batch batchBoundary) ([]ResultRow, error) {
	if element := s.cache[ordinal]; element != nil {
		s.lru.MoveToFront(element)
		return decodeRows(element.Value.(cachedBatch).data, batch)
	}
	data := make([]byte, int(batch.metadataLength))
	if err := readExact(ctx, s.files.Metadata, data, batch.metadataOffset); err != nil {
		return nil, err
	}
	rows, err := decodeRows(data, batch)
	if err != nil {
		return nil, err
	}
	s.cacheBatch(ordinal, data)
	return rows, nil
}

// Open проверяет schema/identity и восстанавливает полный CommitBatch префикс.
// ctx ограничивает чтение; files остаются у caller. Возвращает read-only Store
// либо ошибку повреждения/версии/I/O. Оборванный последний index frame отмечается
// Tail и не превращается в Completed; файлы и неподтверждённый хвост не меняются.
func Open(ctx context.Context, files Backends, identity Identity) (*Store, error) {
	if ctx == nil || files.Metadata == nil || files.Payload == nil || files.Index == nil || !identity.valid() {
		return nil, ErrInvalid
	}
	var sizes [3]uint64
	for i, file := range []document.PageBackend{files.Metadata, files.Payload, files.Index} {
		var err error
		sizes[i], err = file.Size(ctx)
		if err != nil {
			return nil, err
		}
		if sizes[i] < headerBytes || sizes[i] > math.MaxInt64 {
			return nil, ErrCorrupt
		}
		var header [headerBytes]byte
		if err = readExact(ctx, file, header[:], 0); err != nil {
			return nil, err
		}
		if header != fileHeader(identity, byte(i+1)) {
			return nil, ErrCorrupt
		}
	}
	s := newStore(files, identity)
	s.readOnly = true
	for offset := uint64(headerBytes); offset <= sizes[2] && sizes[2]-offset >= commitBytes; offset += commitBytes {
		var data [commitBytes]byte
		if err := readExact(ctx, files.Index, data[:], offset); err != nil {
			return nil, err
		}
		batch, err := decodeCommit(data[:])
		if err != nil {
			if sizes[2]-offset == commitBytes {
				s.tail = true
				break
			}
			return nil, err
		}
		if batch.first != s.boundary.Rows || batch.matchesBefore != s.boundary.Matches || batch.metadataOffset != s.boundary.MetadataBytes || batch.metadataOffset > sizes[0] || batch.metadataLength > sizes[0]-batch.metadataOffset || batch.payloadEnd < s.boundary.PayloadBytes || batch.payloadEnd > sizes[1] {
			return nil, ErrCorrupt
		}
		if _, err = s.readBatch(ctx, s.batches, batch); err != nil {
			return nil, err
		}
		s.boundary = Boundary{Rows: batch.first + batch.rows, Matches: batch.matchesBefore + batch.matches, MetadataBytes: batch.metadataOffset + batch.metadataLength, PayloadBytes: batch.payloadEnd, IndexBytes: offset + commitBytes}
		s.batches++
	}
	s.written = s.boundary.PayloadBytes
	s.flushed = s.written
	s.tail = s.tail || sizes[0] != s.boundary.MetadataBytes || sizes[1] != s.boundary.PayloadBytes || sizes[2] != s.boundary.IndexBytes
	return s, nil
}

// ReadPage читает count последовательных строк с нулевого first, count ≤256.
// ctx ограничивает I/O. Возвращает только принадлежащие caller metadata объекты,
// меньше count на конце либо ошибку. Поиск batch — O(log batches), RAM ≤8 МиБ
// кэша и одна рабочая страница; номер результата не ограничен Qt int.
func (s *Store) ReadPage(ctx context.Context, first uint64, count uint32) ([]ResultRow, error) {
	if s == nil || ctx == nil || count == 0 || count > MaxBatchRows {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if first >= s.boundary.Rows {
		return nil, nil
	}
	low, high := uint64(0), s.batches
	if s.havePageHint && s.pageHint < s.batches {
		batch, err := s.readCommit(ctx, s.pageHint)
		if err != nil {
			return nil, err
		}
		if first >= batch.first && first < batch.first+batch.rows {
			low, high = s.pageHint, s.pageHint
		}
	}
	for low < high {
		mid := low + (high-low)/2
		batch, err := s.readCommit(ctx, mid)
		if err != nil {
			return nil, err
		}
		if first >= batch.first+batch.rows {
			low = mid + 1
		} else {
			high = mid
		}
	}
	out := make([]ResultRow, 0, int(count))
	for ordinal := low; ordinal < s.batches && len(out) < int(count); ordinal++ {
		batch, err := s.readCommit(ctx, ordinal)
		if err != nil {
			return nil, err
		}
		rows, err := s.readBatch(ctx, ordinal, batch)
		if err != nil {
			return nil, err
		}
		start := uint64(0)
		if first > batch.first {
			start = first - batch.first
		}
		if start > uint64(len(rows)) {
			return nil, ErrCorrupt
		}
		end := min(uint64(len(rows)), start+uint64(int(count)-len(out)))
		out = append(out, rows[start:end]...)
		s.pageHint, s.havePageHint = ordinal, true
		if first+uint64(len(out)) == batch.first+batch.rows {
			s.pageHint = ordinal + 1
		}
	}
	return out, nil
}

// ReadPayload читает logical [offset,offset+length) ref порциями ≤64 КиБ.
// ctx задаёт отмену, emit заимствует проверенный по CRC frame до возврата.
// Возвращает ошибку границ/I/O/CRC/emit; при чтении целого blob также проверяется
// SHA-256. Получатель не публикует полученный префикс как полный до nil результата.
func (s *Store) ReadPayload(ctx context.Context, ref PayloadRef, offset, length uint64, emit func([]byte) error) error {
	if s == nil || ctx == nil || emit == nil || offset > ref.Length || length > ref.Length-offset {
		return ErrInvalid
	}
	end, err := refEnd(ref)
	if err != nil {
		return err
	}
	s.mu.Lock()
	limit := s.written
	if end <= limit && s.recentReadRef == ref && ref.Length <= payloadFrameBytes {
		data := append([]byte(nil), s.recentRead[offset:offset+length]...)
		s.mu.Unlock()
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = emit(data); err != nil {
			return err
		}
		return ctx.Err()
	}
	s.mu.Unlock()
	if end > limit {
		return ErrInvalid
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	full := offset == 0 && length == ref.Length
	hash := sha256.New()
	buffer := make([]byte, min(uint64(payloadFrameBytes), ref.Length)+8)
	var recentCandidate []byte
	for remaining := length; remaining > 0; {
		frame := offset / payloadFrameBytes
		frameStart := frame * payloadFrameBytes
		frameLength := min(uint64(payloadFrameBytes), ref.Length-frameStart)
		physical := ref.Offset + frame*(payloadFrameBytes+8)
		if err = s.readPayloadFrame(ctx, buffer[:frameLength+8], physical); err != nil {
			return err
		}
		if uint64(binary.LittleEndian.Uint32(buffer[:4])) != frameLength || crc32.Checksum(buffer[8:frameLength+8], resultCRC) != binary.LittleEndian.Uint32(buffer[4:8]) {
			return ErrCorrupt
		}
		start := offset - frameStart
		count := min(remaining, frameLength-start)
		part := buffer[8+start : 8+start+count]
		if full {
			_, _ = hash.Write(part)
			if ref.Length <= payloadFrameBytes {
				recentCandidate = append([]byte(nil), part...)
			}
		}
		if err = emit(part); err != nil {
			return err
		}
		offset += count
		remaining -= count
	}
	if full && !bytes.Equal(hash.Sum(nil), ref.SHA256[:]) {
		return ErrCorrupt
	}
	if full && ref.Length <= payloadFrameBytes {
		s.mu.Lock()
		s.recentRead = append(s.recentRead[:0], recentCandidate...)
		s.recentReadRef = ref
		s.mu.Unlock()
	}
	return ctx.Err()
}

// readPayloadFrame объединяет immutable файловый префикс и ещё не сброшенный
// staging буфер. Копирование pending bytes под mu допускает concurrent Commit:
// после снятия lock уже записанный префикс не меняется и не перечитывается из RAM.
func (s *Store) readPayloadFrame(ctx context.Context, data []byte, offset uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if offset > s.written || uint64(len(data)) > s.written-offset {
		s.mu.Unlock()
		return ErrCorrupt
	}
	diskBytes := uint64(0)
	if offset < s.flushed {
		diskBytes = min(uint64(len(data)), s.flushed-offset)
	}
	if diskBytes < uint64(len(data)) {
		pendingStart := offset + diskBytes - s.flushed
		pendingLength := uint64(len(data)) - diskBytes
		if pendingStart > uint64(len(s.payloadBuffer)) || pendingLength > uint64(len(s.payloadBuffer))-pendingStart {
			s.mu.Unlock()
			return ErrCorrupt
		}
		copy(data[diskBytes:], s.payloadBuffer[pendingStart:pendingStart+pendingLength])
	}
	s.mu.Unlock()
	if diskBytes > 0 {
		return readExact(ctx, s.files.Payload, data[:diskBytes], offset)
	}
	return nil
}
