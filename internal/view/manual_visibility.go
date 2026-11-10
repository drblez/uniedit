package view

import "context"

// BuildManualVisibility строит дисковую маску исходных строк 1..total без текста.
// ctx отменяет проход; output задаёт новую identity, space допускает каждую порцию,
// excluded возвращает подтверждённый признак исключения строки. Память одной
// страницы ≤8 КиБ; результат готов только после полного Commit либо ошибка draft.
func BuildManualVisibility(ctx context.Context, total uint64, output *VisibilityWriter, space func(context.Context, uint64) error, excluded func(context.Context, uint64) (bool, error)) (*VisibilityStore, error) {
	if ctx == nil || total == 0 || output == nil || space == nil || excluded == nil {
		return nil, ErrFilterInvalid
	}
	prefix := uint64(0)
	for start := uint64(1); start <= total; {
		count := min(VisibilityPageLines, total-start+1)
		bitmap := make([]byte, (count+7)/8)
		visible := uint64(0)
		for i := uint64(0); i < count; i++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			yes, err := excluded(ctx, start+i)
			if err != nil {
				return nil, err
			}
			if yes {
				bitmap[i/8] |= 1 << (i % 8)
				visible++
			}
		}
		page := VisibilityPage{Generation: output.Identity().Generation, FirstSourceLine: start, Count: uint32(count), Kind: VisibilityBitmap, VisibleCount: visible, PrefixVisibleCount: prefix, Bits: bitmap}
		if visible == 0 {
			page.Kind = VisibilityNone
			page.Bits = nil
		} else if visible == count {
			page.Kind = VisibilityAll
			page.Bits = nil
		}
		if err := space(ctx, uint64(len(page.Bits))+visibilityEntryBytes); err != nil {
			return nil, err
		}
		if err := output.Append(ctx, page); err != nil {
			return nil, err
		}
		prefix += visible
		if count == total-start+1 {
			break
		}
		start += count
	}
	return output.Commit(ctx)
}
