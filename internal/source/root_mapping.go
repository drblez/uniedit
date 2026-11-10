package source

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// errRootMapComplete останавливает внутренний проход после найденной границы без ошибки I/O.
var errRootMapComplete = errors.New("диапазон переведён")

// errRootMapCodec требует перейти от быстрого mapping к строгому codec диапазона.
var errRootMapCodec = errors.New("для диапазона требуется codec")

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
	// У UTF-8 диапазонов raw offsets уже являются UTF-8 offsets. Проходим
	// metadata pieces, не декодируем весь префикс на каждое нажатие клавиши.
	fast := document.DocRange{}
	if start == 0 {
		fast.Start = span.Start
	}
	if end == 0 {
		fast.End = span.Start
		return fast, nil
	}
	var prefix uint64
	fastErr := provenance.WalkRange(ctx, span, func(raw document.RawRange) error {
		if raw.Piece.Encoding != document.UTF8 {
			return errRootMapCodec
		}
		next, err := document.Add64(prefix, raw.Piece.Length)
		if err != nil {
			return err
		}
		if fast.Start.RootID == 0 && start >= prefix && start <= next {
			fast.Start = raw.Range.Start
			fast.Start.Offset += start - prefix
		}
		if end >= prefix && end <= next {
			fast.End = raw.Range.Start
			fast.End.Offset += end - prefix
			return errRootMapComplete
		}
		prefix = next
		return nil
	})
	if errors.Is(fastErr, errRootMapComplete) {
		if fast.Start.RootID == 0 {
			return document.DocRange{}, document.ErrInvalid
		}
		if err := checkRootRange(ctx, provenance, fast, resolver); err != nil {
			return document.DocRange{}, err
		}
		return fast, nil
	}
	if fastErr != nil && !errors.Is(fastErr, errRootMapCodec) {
		return document.DocRange{}, fastErr
	}
	if fastErr == nil {
		return document.DocRange{}, document.ErrInvalid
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
		// Конец единицы — по длине проекции; позиции внутри тройки UTF-16
		// отображения не имеют и дают ErrInvalidEncoding.
		next, err := document.Add64(value.RangeUTF8Offset, uint64(value.Len()))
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
