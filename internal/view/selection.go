package view

import (
	"context"
	"errors"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// ValidateVisibleEdit проверяет весь исходный raw диапазон до начала мутации.
// ctx/input/mask заимствуются одной версии; start/end — global stored offsets
// (у файла с BOM). Возвращает ErrHiddenRange при любом hidden byte/пустом cursor
// в скрытой строке; ошибка не изменяет root/history и не раскрывает строки молча.
func ValidateVisibleEdit(ctx context.Context, input search.JobInput, mask *VisibilityStore, start, end uint64) error {
	if err := visibleInputValid(ctx, input, mask, start, end); err != nil {
		return err
	}
	found := false
	err := input.Scan(ctx, nil, nil, func(line search.PreparedLine) error {
		intersects := line.RawStart < end && line.NextRaw > start
		if start == end {
			intersects = line.RawStart <= start && start < line.NextRaw || start == input.Bytes && line.NextRaw == start && line.EOL == ""
		}
		if !intersects {
			return nil
		}
		found = true
		visible, err := mask.Contains(ctx, line.Number)
		if err != nil {
			return err
		}
		if !visible {
			return ErrHiddenRange
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Scanner не выпускает синтетическую пустую EOF строку после EOL.
	if start == end && start == input.Bytes && !found {
		visible, err := mask.Contains(ctx, mask.Stats().Lines)
		if err != nil {
			return err
		}
		if !visible {
			return ErrHiddenRange
		}
		found = true
	}
	if !found {
		return document.ErrInvalid
	}
	return input.Verify(ctx)
}

// StreamVisibleSelection копирует лишь видимые части исходного raw диапазона.
// ctx/input/mask/start/end имеют контракт ValidateVisibleEdit; emit синхронно
// заимствует порции проекции ≤64 КиБ из целых единиц. Исходные EOL сохранены;
// скрытые строки и декоративные markers отсутствуют. Возвращает ошибку
// версии/I/O/Unicode/Cancel, не публикуя clipboard самостоятельно и не
// ограничивая размер выделения.
func StreamVisibleSelection(ctx context.Context, input search.JobInput, mask *VisibilityStore, start, end uint64, emit func([]byte) error) error {
	if emit == nil {
		return document.ErrInvalid
	}
	if err := visibleInputValid(ctx, input, mask, start, end); err != nil {
		return err
	}
	err := input.Scan(ctx, nil, nil, func(line search.PreparedLine) error {
		if line.RawStart >= end || line.NextRaw <= start {
			return nil
		}
		visible, err := mask.Contains(ctx, line.Number)
		if err != nil || !visible {
			return err
		}
		raw := line.RawStart
		// consume проходит целые единицы проекции text, выдаёт входящие в выделение
		// и возвращает их длину; остаток — начало единицы, разрезанной порцией.
		consume := func(text []byte, final bool) (int, error) {
			// Один потоковый chunk может содержать как начальный/конечный partial row,
			// так и UTF-16/legacy pieces: ширину raw определяет provenance, не len(UTF8).
			first, last := -1, 0
			offset := 0
			for offset < len(text) {
				n, width, e := input.Coordinates.UnitAt(ctx, raw, text[offset:], final)
				if e != nil {
					return 0, e
				}
				if n == 0 {
					break
				}
				next, e := document.Add64(raw, width)
				if e != nil {
					return 0, e
				}
				if raw < start && start < next || raw < end && end < next {
					return 0, document.ErrInvalid
				}
				if raw >= start && next <= end {
					if first < 0 {
						first = offset
					}
					last = offset + n
				}
				raw = next
				offset += n
			}
			if first >= 0 {
				if e := emit(text[first:last]); e != nil {
					return 0, e
				}
			}
			return offset, nil
		}
		// Порции Stream режутся по размеру, а не по единицам проекции: начало
		// разрезанной единицы (≤3 байтов) дополняется из следующей порции и
		// выдаётся отдельным вызовом emit, чтобы порция не превышала 64 КиБ.
		var carry [2 * utf8.UTFMax]byte
		carried, streamed := 0, uint64(0)
		if err = line.Stream(ctx, func(text []byte) error {
			streamed += uint64(len(text))
			final := streamed == line.Bytes
			if carried != 0 {
				take := copy(carry[carried:], text)
				n, e := consume(carry[:carried+take], final && take == len(text))
				if e != nil {
					return e
				}
				if n < carried {
					carried += take
					return nil
				}
				text = text[n-carried:]
			}
			n, e := consume(text, final)
			if e != nil {
				return e
			}
			carried = copy(carry[:], text[n:])
			return nil
		}); err != nil {
			return err
		}
		ending := []byte(nil)
		switch line.EOL {
		case document.LF:
			ending = []byte{'\n'}
		case document.CR:
			ending = []byte{'\r'}
		case document.CRLF:
			ending = []byte{'\r', '\n'}
		}
		_, err = consume(ending, true)
		return err
	})
	if err != nil {
		return err
	}
	return input.Verify(ctx)
}

// visibleInputValid не позволяет применить derived mask к другой версии root.
func visibleInputValid(ctx context.Context, input search.JobInput, mask *VisibilityStore, start, end uint64) error {
	if ctx == nil || mask == nil || input.Scan == nil || input.Verify == nil || input.Coordinates == nil || start > end || end > input.Bytes {
		return document.ErrInvalid
	}
	identity := mask.Identity()
	if identity.RootID != input.Version.RootID || identity.Revision != input.Version.Revision {
		return ErrFilterStale
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return input.Verify(ctx)
}

// IsHiddenSelection распознаёт отказ до Commit для общего UI/команд.
// err — исходная ошибка операции; true требует явного раскрытия диапазона.
func IsHiddenSelection(err error) bool { return errors.Is(err, ErrHiddenRange) }
