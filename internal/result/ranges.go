package result

import (
	"context"
	"encoding/binary"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// matchRangeBytes фиксирует schema 1 одного диапазона, а не число диапазонов строки.
const matchRangeBytes = 104

// validateMatch проверяет версию, известность и монотонность известных координат.
func validateMatch(m MatchRange) error {
	if m.Revision == 0 || m.Range.Validate() != nil {
		return ErrInvalid
	}
	for _, count := range []document.Count{m.RawStart, m.RawEnd, m.UTF8Start, m.UTF8End, m.RunePosition} {
		if count.Validate() != nil {
			return ErrInvalid
		}
	}
	if m.RawStart.Known != m.RawEnd.Known || m.UTF8Start.Known != m.UTF8End.Known || m.RawStart.Known && m.RawStart.Value > m.RawEnd.Value || m.UTF8Start.Known && m.UTF8Start.Value > m.UTF8End.Value {
		return ErrInvalid
	}
	return nil
}

// encodeMatch записывает fixed-width координаты и отдельные флаги Known.
func encodeMatch(m MatchRange) [matchRangeBytes]byte {
	var data [matchRangeBytes]byte
	values := []uint64{uint64(m.Revision), uint64(m.Range.Start.RootID), uint64(m.Range.Start.PieceID), m.Range.Start.Offset, uint64(m.Range.End.RootID), uint64(m.Range.End.PieceID), m.Range.End.Offset, m.RawStart.Value, m.RawEnd.Value, m.UTF8Start.Value, m.UTF8End.Value, m.RunePosition.Value}
	for i, value := range values {
		binary.LittleEndian.PutUint64(data[i*8:], value)
	}
	for i, count := range []document.Count{m.RawStart, m.RawEnd, m.UTF8Start, m.UTF8End, m.RunePosition} {
		if count.Known {
			data[96] |= 1 << i
		}
	}
	return data
}

// decodeMatch не подменяет неизвестные offsets нулями и проверяет reserved bytes.
func decodeMatch(data []byte) (MatchRange, error) {
	if len(data) != matchRangeBytes || data[96]&0xe0 != 0 {
		return MatchRange{}, ErrCorrupt
	}
	for _, value := range data[97:] {
		if value != 0 {
			return MatchRange{}, ErrCorrupt
		}
	}
	value := func(index int) uint64 { return binary.LittleEndian.Uint64(data[index*8:]) }
	count := func(index, bit int) document.Count {
		return document.Count{Value: value(index), Known: data[96]&(1<<bit) != 0}
	}
	m := MatchRange{Revision: document.Revision(value(0)), Range: document.DocRange{Start: document.DocPosition{RootID: document.RootID(value(1)), PieceID: document.PieceID(value(2)), Offset: value(3)}, End: document.DocPosition{RootID: document.RootID(value(4)), PieceID: document.PieceID(value(5)), Offset: value(6)}}, RawStart: count(7, 0), RawEnd: count(8, 1), UTF8Start: count(9, 2), UTF8End: count(10, 3), RunePosition: count(11, 4)}
	if validateMatch(m) != nil {
		return MatchRange{}, ErrCorrupt
	}
	return m, nil
}

// AppendRanges получает из next полный упорядоченный поток MatchRange без массива
// всех совпадений. ctx задаёт отмену. Возвращает immutable reference/count либо
// ошибку callback/координат/I/O; ошибка не подтверждает частичную строку.
func (s *Store) AppendRanges(ctx context.Context, next func() (MatchRange, bool, error)) (RangesRef, error) {
	if s == nil || ctx == nil || next == nil {
		return RangesRef{}, ErrInvalid
	}
	count := uint64(0)
	var revision document.Revision
	var root document.RootID
	payload, err := s.AppendPayload(ctx, func(emit func([]byte) error) error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			m, ok, err := next()
			if err != nil || !ok {
				return err
			}
			if count == math.MaxUint64/matchRangeBytes || validateMatch(m) != nil {
				return ErrInvalid
			}
			if count == 0 {
				revision, root = m.Revision, m.Range.Start.RootID
			} else if m.Revision != revision || m.Range.Start.RootID != root {
				return ErrInvalid
			}
			data := encodeMatch(m)
			if err = emit(data[:]); err != nil {
				return err
			}
			count++
		}
	})
	if err != nil {
		return RangesRef{}, err
	}
	return RangesRef{Payload: payload, Count: count, Revision: revision, RootID: root}, nil
}

// ReadRanges перечисляет все сохранённые диапазоны ref с bounded рабочим буфером.
// ctx управляет отменой, emit получает значение MatchRange и может остановить
// чтение ошибкой. Возвращает ошибку схемы/CRC/I/O/emit; Count не обрезается.
func (s *Store) ReadRanges(ctx context.Context, ref RangesRef, emit func(MatchRange) error) error {
	return s.readRangeSpan(ctx, ref, 0, ref.Count, emit)
}

// ReadRangePage перечисляет count≤256 диапазонов с нулевого first внутри ref.
// ctx ограничивает I/O, emit получает отдельный диапазон. Возвращает ошибку
// границ/CRC/I/O/callback; на конце count автоматически уменьшается. Индекс blob
// позволяет перейти к дальнему совпадению без чтения предыдущих диапазонов.
func (s *Store) ReadRangePage(ctx context.Context, ref RangesRef, first uint64, count uint32, emit func(MatchRange) error) error {
	if count == 0 || count > MaxBatchRows || first > ref.Count {
		return ErrInvalid
	}
	return s.readRangeSpan(ctx, ref, first, min(uint64(count), ref.Count-first), emit)
}

// readRangeSpan читает fixed-width subset, не меняя ref полного immutable blob.
func (s *Store) readRangeSpan(ctx context.Context, ref RangesRef, first, length uint64, emit func(MatchRange) error) error {
	if s == nil || ctx == nil || emit == nil || ref.Count > math.MaxUint64/matchRangeBytes || ref.Payload.Length != ref.Count*matchRangeBytes {
		return ErrInvalid
	}
	if first > ref.Count || length > ref.Count-first {
		return ErrInvalid
	}
	var record [matchRangeBytes]byte
	used := 0
	count := uint64(0)
	err := s.ReadPayload(ctx, ref.Payload, first*matchRangeBytes, length*matchRangeBytes, func(data []byte) error {
		for len(data) > 0 {
			n := copy(record[used:], data)
			used += n
			data = data[n:]
			if used == len(record) {
				m, err := decodeMatch(record[:])
				if err != nil {
					return err
				}
				if m.Revision != ref.Revision || m.Range.Start.RootID != ref.RootID {
					return ErrCorrupt
				}
				if err = emit(m); err != nil {
					return err
				}
				count++
				used = 0
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if used != 0 || count != length {
		return ErrCorrupt
	}
	return nil
}
