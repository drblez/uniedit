package app

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// gutterLineAnchor доказывает номер в конкретной immutable RootID/позиции.
type gutterLineAnchor struct {
	root      document.RootID
	raw, line uint64
}

// gutterLineAt считает от ближайшей доказанной точки; назад достаточно окна до
// LOCATE anchor. Нет полного line index, нумерация экрана не объявляется исходной.
func (o *desktopOwner) gutterLineAt(ctx context.Context, r *desktopRecord, target uint64) (uint64, error) {
	e := r.editor
	a := r.gutterAnchor
	if a.root != e.Root.ID() || a.line == 0 {
		a = gutterLineAnchor{root: e.Root.ID(), line: 1}
		stats := e.Root.Stats()
		// EOF — вторая доказанная точка, если агрегат числа EOL известен.
		// После Undo в дальнем окне это исключает повторный проход от начала.
		if stats.LineBreaks.Known && stats.LineBreaks.Value < math.MaxUint64 && target <= stats.StoredBytes && stats.StoredBytes-target < target {
			a.raw, a.line = stats.StoredBytes, stats.LineBreaks.Value+1
		}
	}
	first, last := a.raw, target
	backward := false
	if first > last {
		first, last = last, first
		backward = true
	}
	counter := source.NewLineCounter(1, first)
	err := e.rawRunes(ctx, first, last, func(value lineRune) error {
		_, _, err := counter.Feed(source.DecodedRune{Value: value.value, RawStart: value.start, RawEnd: value.end})
		return err
	})
	if err != nil {
		return 0, err
	}
	if counter.State().PendingCR {
		next := rune(0)
		if last < e.Root.Stats().StoredBytes {
			err = e.rawRunes(ctx, last, min(e.Root.Stats().StoredBytes, last+min(uint64(4), e.Root.Stats().StoredBytes-last)), func(value lineRune) error { next = value.value; return errLineLocated })
			if err != nil && !errors.Is(err, errLineLocated) {
				return 0, err
			}
		}
		if next != '\n' {
			if _, _, err = counter.Finish(); err != nil {
				return 0, err
			}
		}
	}
	delta := counter.State().Line - 1
	line := a.line
	if backward {
		if delta >= line {
			return 0, document.ErrInvalid
		}
		line -= delta
	} else {
		if delta > math.MaxUint64-line {
			return 0, document.ErrOverflow
		}
		line += delta
	}
	r.gutterAnchor = gutterLineAnchor{root: e.Root.ID(), raw: target, line: line}
	return line, nil
}

// publishGutterRows отправляет только bounded metadata текущего viewport, после
// полного Finish. Неподтверждённый line ID остаётся недоступным для ввода.
func (o *desktopOwner) publishGutterRows(ctx context.Context, r *desktopRecord) error {
	if !o.lineGutter || r.editor == nil || r.pendingProjection || r.handle == r.gutterView && r.generation == r.gutterGeneration {
		return nil
	}
	labels := make([]byte, 0, 64<<10)
	// Отдельный local флаг не смешивает частичный metadata append с подтверждением
	// generation: при ошибке следующий вызов начинает новую полную передачу.
	first := true
	sendChunk := func(final bool) error {
		request := o.request(r, qt.LineRowsCommand)
		if !first {
			request.Arg0 = 1
		}
		if final {
			request.Arg1 = 1
		}
		_, err := o.client.Call(ctx, request, labels)
		if err != nil {
			return err
		}
		first = false
		labels = labels[:0]
		return nil
	}
	appendPair := func(offset, line uint64) error {
		if line == 0 {
			return nil
		}
		if len(labels) == cap(labels) {
			if err := sendChunk(false); err != nil {
				return err
			}
		}
		var pair [16]byte
		binary.LittleEndian.PutUint64(pair[:], offset)
		binary.LittleEndian.PutUint64(pair[8:], line)
		labels = append(labels, pair[:]...)
		return nil
	}
	if !r.full && r.page != nil && len(r.page.Fragments) > 0 {
		var proved uint64
		for index, fragment := range r.page.Fragments {
			line := fragment.OriginalLine.Number
			if !line.Known {
				if index == 0 {
					raw, err := r.editor.Root.StoredOffsetOf(ctx, fragment.Range.Start)
					if err != nil {
						return err
					}
					proved, err = o.gutterLineAt(ctx, r, raw)
					if err != nil {
						return err
					}
				}
				line = document.Count{Known: true, Value: proved}
			} else {
				proved = line.Value
			}
			if err := appendPair(r.page.WindowMap.Segments[index].LocalStart, line.Value); err != nil {
				return err
			}
			text := string(fragment.Text)
			if !fragment.ContinuesAfter && (strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\r")) {
				if proved == math.MaxUint64 {
					return document.ErrOverflow
				}
				proved++
			}
			if index == len(r.page.Fragments)-1 && !r.page.More && proved != line.Value {
				if err := appendPair(r.page.WindowMap.Length, proved); err != nil {
					return err
				}
			}
		}
	}
	if err := sendChunk(true); err != nil {
		return err
	}
	r.gutterView, r.gutterGeneration = r.handle, r.generation
	return nil
}
