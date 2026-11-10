package search

import (
	"context"
	"errors"
)

// FoundMatch сохраняет исходную строку и точные глобальные координаты первого hit.
type FoundMatch struct {
	// Match относится к одной Input.Version, не к текущей native проекции.
	Match MappedMatch
	// SourceLine — исходный номер с 1, подсчитан в том же проходе.
	SourceLine uint64
}

// FindNextInput читает pinned input с общим LineScanner, без отдельного matcher.
// ctx задаёт отмену, fromRaw — глобальная logical raw граница cursor, skipEmpty
// исключает только уже показанный нулевой hit ровно на cursor. Возвращает точный
// первый диапазон/строку, found=false при EOF либо ошибку; wrap не выполняется.
func FindNextInput(ctx context.Context, input JobInput, scan LineScanner, fromRaw uint64, skipEmpty bool) (found FoundMatch, ok bool, failure error) {
	if ctx == nil || input.Scan == nil || input.Verify == nil || input.Coordinates == nil || scan == nil || fromRaw > input.Bytes {
		return found, false, ErrInvalid
	}
	if err := input.Verify(ctx); err != nil {
		return found, false, err
	}
	stop := errors.New("первое подтверждённое совпадение")
	err := input.Scan(ctx, nil, nil, func(line PreparedLine) error {
		if line.RawEnd < fromRaw {
			return nil
		}
		mapper, err := NewLineMapper(line, input.Coordinates, input.Version.Revision)
		if err != nil {
			return err
		}
		return scan(ctx, line, func(hit Match) error {
			mapped, err := mapper.Map(ctx, hit)
			if err != nil {
				return err
			}
			if mapped.RawStart < fromRaw || skipEmpty && mapped.RawStart == fromRaw && mapped.RawEnd == fromRaw {
				return nil
			}
			found = FoundMatch{Match: mapped, SourceLine: line.Number}
			return stop
		})
	})
	if err != nil && !errors.Is(err, stop) {
		return found, false, err
	}
	if verify := input.Verify(ctx); verify != nil {
		return FoundMatch{}, false, verify
	}
	return found, errors.Is(err, stop), nil
}
