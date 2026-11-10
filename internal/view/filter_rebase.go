package view

import (
	"context"
	"math"
)

// RebaseManualVisibility переносит исключения вне изменённых исходных строк.
// ctx/old/output заимствуются; first/after — включительное начало и исключительный
// конец затронутых старых строк; total — полный новый logical line count. Внутри
// changed диапазона исключений быть не должно: ValidateVisibleEdit проверяется
// до Commit. space допускает каждую запись. Возвращает полный новый mask либо
// ошибку; новые строки не наследуют случайные old line IDs после вставки/удаления.
func RebaseManualVisibility(ctx context.Context, old *VisibilityStore, first, after, total uint64, output *VisibilityWriter, space func(context.Context, uint64) error) (*VisibilityStore, error) {
	if ctx == nil || old == nil || output == nil || space == nil || first == 0 || after < first || old.header.lines == math.MaxUint64 || after > old.header.lines+1 || total == 0 {
		return nil, ErrFilterInvalid
	}
	before, err := old.Rank(ctx, first-1)
	if err != nil {
		return nil, err
	}
	end, err := old.Rank(ctx, after-1)
	if err != nil {
		return nil, err
	}
	if before != end {
		return nil, ErrHiddenRange
	}
	newAfter := after
	if total >= old.header.lines {
		delta := total - old.header.lines
		if delta > math.MaxUint64-after {
			return nil, ErrFilterInvalid
		}
		newAfter += delta
	} else {
		delta := old.header.lines - total
		if delta > after-first {
			return nil, ErrFilterInvalid
		}
		newAfter -= delta
	}
	return BuildManualVisibility(ctx, total, output, space, func(ctx context.Context, line uint64) (bool, error) {
		if line >= first && line < newAfter {
			return false, nil
		}
		oldLine := line
		if line >= newAfter {
			if total >= old.header.lines {
				oldLine -= total - old.header.lines
			} else {
				oldLine += old.header.lines - total
			}
		}
		return old.Contains(ctx, oldLine)
	})
}
