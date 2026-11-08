package source

import (
	"context"
	"errors"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

var errRootMapComplete = errors.New("диапазон переведён")

// MapRootUTF8Range переводит UTF-8 offsets относительно span в raw DocPosition
// той же immutable ревизии. Это потоковый fallback без индекса: O(B) до end,
// O(1) памяти, один store одновременно. Рабочее окно задаётся span, размер всего
// документа не ограничивается. Середина кодовой точки и выход за span запрещены.
func MapRootUTF8Range(ctx context.Context, provenance *document.Provenance, span document.DocRange, resolver PieceResolver, start, end uint64) (document.DocRange, error) {
	if start > end {
		return document.DocRange{}, document.ErrInvalid
	}
	if err := checkRootRange(ctx, provenance, span, resolver); err != nil {
		return document.DocRange{}, err
	}
	result := document.DocRange{}
	haveStart, haveEnd := start == 0, end == 0
	if haveStart {
		result.Start = span.Start
	}
	if haveEnd {
		result.End = span.Start
		return result, nil
	}
	err := ReadRootRunes(ctx, provenance, span, resolver, func(value RootRune) error {
		next, err := document.Add64(value.RangeUTF8Offset, uint64(utf8.RuneLen(value.Value)))
		if err != nil {
			return err
		}
		endpoint := func(offset uint64, position *document.DocPosition, found *bool) error {
			if *found {
				return nil
			}
			if offset == value.RangeUTF8Offset {
				*position = value.Range.Start
				*found = true
			} else if offset == next {
				*position = value.Range.End
				*found = true
			} else if offset > value.RangeUTF8Offset && offset < next {
				return ErrInvalidEncoding
			}
			return nil
		}
		if err = endpoint(start, &result.Start, &haveStart); err != nil {
			return err
		}
		if err = endpoint(end, &result.End, &haveEnd); err != nil {
			return err
		}
		if haveStart && haveEnd {
			return errRootMapComplete
		}
		return nil
	})
	if err != nil && !errors.Is(err, errRootMapComplete) {
		return document.DocRange{}, err
	}
	if !haveStart || !haveEnd {
		return document.DocRange{}, document.ErrInvalid
	}
	return result, nil
}
