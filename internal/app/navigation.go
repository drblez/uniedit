package app

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// lineRune удерживает одну кодовую точку ограниченного обратного окна.
type lineRune struct {
	value      rune
	start, end uint64
}

// errLineLocated завершает поток после найденной строки, не обозначая ошибку I/O.
var errLineLocated = errors.New("граница строки найдена")

// rawRunes декодирует bounded raw span с абсолютными stored offsets.
func (e *Editor) rawRunes(ctx context.Context, start, end uint64, emit func(lineRune) error) error {
	a, err := e.positionBeforeBoundary(ctx, start)
	if err != nil {
		return err
	}
	b, err := e.positionBeforeBoundary(ctx, end)
	if err != nil {
		return err
	}
	raw, err := e.Root.StoredOffsetOf(ctx, a)
	if err != nil {
		return err
	}
	p, err := document.NewProvenance(e.Root)
	if err != nil {
		return err
	}
	return source.ReadRootRunes(ctx, p, document.DocRange{Start: a, End: b}, e.Resolver(), func(r source.RootRune) error {
		// Каждый piece может иметь собственную кодировку (например UTF-8 add
		// рядом с UTF-16 base); формат сохранения root не определяет raw длину.
		count := r.Range.End.Offset - r.Range.Start.Offset
		point := lineRune{value: r.Value, start: raw, end: raw + count}
		raw += count
		return emit(point)
	})
}

// previousLineStart ищет последнее окончание до before, не разбивая CRLF на две
// строки. Каждое обратное окно ограничено 64 КиБ; длинная строка не копируется целиком.
func (e *Editor) previousLineStart(ctx context.Context, before uint64) (uint64, error) {
	return e.previousLineStarts(ctx, before, 1)
}

// previousLineStarts ищет count окончаний одним обратным проходом. PageUp не
// открывает и не декодирует те же 64 КиБ заново для каждой из 25 строк.
func (e *Editor) previousLineStarts(ctx context.Context, before uint64, count int) (uint64, error) {
	next := rune(0)
	// Lookahead отличает CR непосредственно перед before от первой половины CRLF.
	if before < e.Root.Stats().StoredBytes {
		end := min(e.Root.Stats().StoredBytes, before+4)
		if err := e.rawRunes(ctx, before, end, func(r lineRune) error { next = r.value; return errLineLocated }); err != nil && !errors.Is(err, errLineLocated) {
			return 0, err
		}
	}
	for before > 0 {
		start := before - min(before, 64<<10)
		a, err := e.positionBeforeBoundary(ctx, start)
		if err != nil {
			return 0, err
		}
		start, err = e.Root.StoredOffsetOf(ctx, a)
		if err != nil {
			return 0, err
		}
		points := make([]lineRune, 0, 16<<10)
		if err = e.rawRunes(ctx, start, before, func(r lineRune) error { points = append(points, r); return nil }); err != nil {
			return 0, err
		}
		for i := len(points) - 1; i >= 0; i-- {
			r := points[i]
			if r.value == '\n' || r.value == '\r' && next != '\n' {
				count--
				if count == 0 {
					return r.end, nil
				}
			}
			next = r.value
		}
		before = start
	}
	return 0, nil
}

// lineTarget ищет конец/следующую строку и позицию заданного экранного столбца.
// Tabs имеют шаг 4, как в native Scintilla; сканирование прекращается у первого EOL.
func (e *Editor) lineTarget(ctx context.Context, start, column uint64) (target, end, next uint64, failure error) {
	target, end, next = start, start, start
	var col uint64
	var cr bool
	var found bool
	err := e.rawRunes(ctx, start, e.Root.Stats().StoredBytes, func(r lineRune) error {
		if cr {
			if r.value == '\n' {
				next = r.end
			}
			return errLineLocated
		}
		if r.value == '\r' || r.value == '\n' {
			end = r.start
			next = r.end
			cr = r.value == '\r'
			if !found {
				target = end
				found = true
			}
			if cr {
				return nil
			}
			return errLineLocated
		}
		if !found && col >= column {
			target = r.start
			found = true
		}
		if r.value == '\t' {
			col += 4 - col%4
		} else {
			col++
		}
		end, next = r.end, r.end
		if !found {
			target = r.end
		}
		return nil
	})
	if errors.Is(err, errLineLocated) {
		err = nil
	}
	return target, end, next, err
}

// lineMotion сохраняет столбец при Up/Down и перемещает Page на 25 строк.
// Home/End относятся к логической строке, включая строки длиннее native окна.
func (e *Editor) lineMotion(ctx context.Context, cursor document.DocPosition, key uint32) (document.DocPosition, error) {
	raw, err := e.Root.StoredOffsetOf(ctx, cursor)
	if err != nil {
		return cursor, err
	}
	start, err := e.previousLineStart(ctx, raw)
	if err != nil {
		return cursor, err
	}
	var column uint64
	if err = e.rawRunes(ctx, start, raw, func(r lineRune) error {
		if r.value == '\t' {
			column += 4 - column%4
		} else {
			column++
		}
		return nil
	}); err != nil {
		return cursor, err
	}
	target := start
	if key == 0x01000011 {
		_, target, _, err = e.lineTarget(ctx, start, ^uint64(0))
	} else if key != 0x01000010 {
		steps := 1
		if key == 0x01000016 || key == 0x01000017 {
			steps = 25
		}
		if key == 0x01000013 || key == 0x01000016 {
			if start == 0 {
				target = raw
			} else {
				before := start - 1
				if e.Root.Format().Encoding == document.UTF16LE || e.Root.Format().Encoding == document.UTF16BE {
					before = start - min(start, 2)
				}
				start, err = e.previousLineStarts(ctx, before, steps)
				if err == nil {
					target, _, _, err = e.lineTarget(ctx, start, column)
				}
			}
		} else {
			target, err = e.forwardLineTarget(ctx, start, column, steps)
		}
	}
	if err != nil {
		return cursor, err
	}
	return e.positionBeforeBoundary(ctx, target)
}

// forwardLineTarget пропускает steps строк и находит столбец одним чтением.
// CRLF считается один раз даже на границе порций; конец файла зажимает движение.
func (e *Editor) forwardLineTarget(ctx context.Context, start, column uint64, steps int) (uint64, error) {
	target := start
	var col uint64
	cr := false
	err := e.rawRunes(ctx, start, e.Root.Stats().StoredBytes, func(r lineRune) error {
		if cr {
			cr = false
			if r.value == '\n' {
				target = r.end
				return nil
			}
		}
		if steps > 0 {
			target = r.end
			if r.value == '\r' || r.value == '\n' {
				steps--
				cr = r.value == '\r'
			}
			return nil
		}
		if r.value == '\r' || r.value == '\n' || col >= column {
			target = r.start
			return errLineLocated
		}
		if r.value == '\t' {
			col += 4 - col%4
		} else {
			col++
		}
		target = r.end
		return nil
	})
	if errors.Is(err, errLineLocated) {
		err = nil
	}
	return target, err
}
