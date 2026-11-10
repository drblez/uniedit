package app

import (
	"context"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ReplaceAll подготавливает буквальные неперекрывающиеся замены всего root на
// expected revision. ctx управляет чтением/записью и отменой до единственного
// Commit; request задаёт буквальный образец/Unicode fold/границы слова и From,
// replacement — корректная UTF-8 вставка, group — ненулевой ID общей undo группы.
// Возвращает ошибку ресурса/кодировки/I/O/stale без частичного Commit и не сохраняет
// пользовательский файл. Рабочая память O(образец+порция), результат хранится на диске.
func (e *Editor) ReplaceAll(ctx context.Context, expected document.Revision, request search.Request, replacement string, group uint64) error {
	if !utf8.ValidString(replacement) || request.Pattern == "" || !utf8.ValidString(request.Pattern) {
		return search.ErrInvalid
	}
	whole, err := e.WholeRange(ctx)
	if err != nil {
		return err
	}
	prepared, err := e.BeginEdit(ctx, expected, whole, group)
	if err != nil {
		return err
	}
	defer func() {
		if !prepared.finished {
			_ = prepared.Abort()
		}
	}()
	// SimpleFold меняет UTF-8 длину символа, поэтому удерживаем до четырёх bytes
	// на rune образца плюс lookahead целого слова. Остальной префикс уже не может
	// войти в будущее совпадение и сразу уходит в дисковый add store.
	hold := 4*utf8.RuneCountInString(request.Pattern) + utf8.UTFMax
	pending := make([]byte, 0, hold+64<<10)
	var start, total uint64
	var matches uint64
	appendChunk := func(data []byte) error {
		for len(data) > 0 {
			n := min(len(data), 64<<10)
			if err := prepared.appendExact(ctx, data[:n]); err != nil {
				return err
			}
			data = data[n:]
		}
		return nil
	}
	flush := func(end uint64) error {
		if end < start || end-start > uint64(len(pending)) {
			return search.ErrInvalid
		}
		count := int(end - start)
		if err := appendChunk(pending[:count]); err != nil {
			return err
		}
		pending = pending[count:]
		start = end
		return nil
	}
	err = search.Scan(ctx, func(feed func([]byte) error) error {
		return e.StreamUTF8(ctx, whole, func(data []byte) error {
			// Compact один раз на исходную порцию, а не после каждого совпадения:
			// миллион соседних совпадений не приводит к O(n²) копированию хвоста.
			next := make([]byte, 0, len(pending)+len(data))
			next = append(next, pending...)
			next = append(next, data...)
			pending = next
			total += uint64(len(data))
			if err := feed(data); err != nil {
				return err
			}
			if total > uint64(hold) && total-uint64(hold) > start {
				// Разрез ищется не дальше 3 байтов назад: на серии недопустимых байтов
				// продолжения поиск начала руны дошёл бы до start, и pending рос бы до
				// размера документа. После разреза в pending остаётся hold байтов,
				// поэтому UnitBoundary видит единицу целиком.
				end := start + uint64(source.UnitBoundary(e.Root.Format().Encoding, pending, int(total-uint64(hold)-start)))
				return flush(end)
			}
			return nil
		})
	}, request, func(m search.Match) error {
		if m.Start < start {
			return nil
		} // Перекрывающееся совпадение уже заменённого диапазона.
		if err := flush(m.Start); err != nil {
			return err
		}
		count := m.End - start
		if count > uint64(len(pending)) {
			return search.ErrInvalid
		}
		pending = pending[count:]
		start = m.End
		matches++
		for data := []byte(replacement); len(data) > 0; {
			n := min(len(data), 64<<10)
			if err := prepared.Append(ctx, data[:n]); err != nil {
				return err
			}
			data = data[n:]
		}
		return nil
	})
	if err != nil {
		return err
	}
	if matches == 0 {
		return prepared.Abort()
	}
	if err = flush(total); err != nil {
		return err
	}
	return prepared.Commit(ctx)
}
