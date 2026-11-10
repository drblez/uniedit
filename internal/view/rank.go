package view

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"math/bits"
)

// visibilityPageRank считает prefix только одной bounded страницы.
func visibilityPageRank(page VisibilityPage, count uint64) uint64 {
	if page.Kind == VisibilityAll {
		return count
	}
	if page.Kind == VisibilityNone {
		return 0
	}
	var result uint64
	for _, value := range page.Bits[:count/8] {
		result += uint64(bits.OnesCount8(value))
	}
	if count%8 != 0 {
		result += uint64(bits.OnesCount8(page.Bits[count/8] & byte((1<<(count%8))-1)))
	}
	return result
}

// Rank считает видимые строки ≤sourceLine (0 — пустой prefix).
// ctx управляет bounded I/O; возвращает uint64 count либо ошибку границ/версии.
func (s *VisibilityStore) Rank(ctx context.Context, sourceLine uint64) (uint64, error) {
	if s == nil || ctx == nil {
		return 0, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sourceLine > s.header.lines {
		return 0, document.ErrInvalid
	}
	if sourceLine == 0 {
		return 0, nil
	}
	page, err := s.loadPage(ctx, (sourceLine-1)/VisibilityPageLines)
	if err != nil {
		return 0, err
	}
	return page.PrefixVisibleCount + visibilityPageRank(page, sourceLine-page.FirstSourceLine+1), nil
}

// Select возвращает исходный номер видимой строки ordinal (нумерация с 1).
// ctx управляет I/O; ordinal вне подтверждённого visible total даёт ошибку.
func (s *VisibilityStore) Select(ctx context.Context, ordinal uint64) (uint64, error) {
	if s == nil || ctx == nil {
		return 0, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ordinal == 0 || ordinal > s.header.visible {
		return 0, document.ErrInvalid
	}
	lo, hi := uint64(0), s.header.pages
	for lo < hi {
		mid := lo + (hi-lo)/2
		page, _, _, err := s.readEntry(ctx, mid)
		if err != nil {
			return 0, err
		}
		if page.PrefixVisibleCount+page.VisibleCount < ordinal {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	page, err := s.loadPage(ctx, lo)
	if err != nil {
		return 0, err
	}
	if ordinal <= page.PrefixVisibleCount {
		return 0, ErrVisibilityCorrupt
	}
	within := ordinal - page.PrefixVisibleCount
	if page.Kind == VisibilityAll {
		return page.FirstSourceLine + within - 1, nil
	}
	for i, value := range page.Bits {
		count := uint64(bits.OnesCount8(value))
		if within > count {
			within -= count
			continue
		}
		for within > 1 {
			value &= value - 1
			within--
		}
		return page.FirstSourceLine + uint64(i)*8 + uint64(bits.TrailingZeros8(value)), nil
	}
	return 0, ErrVisibilityCorrupt
}

// Contains проверяет один исходный номер sourceLine с 1, не экранный индекс.
// ctx задаёт срок; возвращает видимость/ошибку, не меняя текущего документа.
func (s *VisibilityStore) Contains(ctx context.Context, sourceLine uint64) (bool, error) {
	if s == nil || ctx == nil {
		return false, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sourceLine == 0 || sourceLine > s.header.lines {
		return false, document.ErrInvalid
	}
	page, err := s.loadPage(ctx, (sourceLine-1)/VisibilityPageLines)
	if err != nil {
		return false, err
	}
	if page.Kind == VisibilityAll {
		return true, nil
	}
	if page.Kind == VisibilityNone {
		return false, nil
	}
	at := sourceLine - page.FirstSourceLine
	return page.Bits[at/8]&(1<<(at%8)) != 0, nil
}
