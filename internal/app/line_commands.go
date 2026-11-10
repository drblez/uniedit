package app

import (
	"context"
	"errors"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// LineDraft адресует immutable подготовленный root до WAL/общего Commit.
// Root/Catalogue и Pages доступны только в PrepareVisibility; новый root ещё
// не опубликован, caller не меняет Document/History и не сохраняет заимствование.
type LineDraft struct {
	Root      *document.Root
	Catalogue *document.StoreCatalogue
	Revision  document.Revision
	Pages     uint64
	// Cursor/Line — подготовленная позиция исходного cursor в новом root.
	Cursor     document.DocPosition
	CursorLine uint64
	CursorRaw  uint64
}

// LineCommandOptions задаёт admission, дисковый preflight и проверку видимости.
// Visible проверяет исходный включительный range перед изменениями. PrepareVisibility
// готовит все derived masks до Commit, возвращает publish/abort callbacks без
// скрытого изменения текста. Для X/XX callback обязателен, read-only поддерживается.
type LineCommandOptions struct {
	Admit             command.Admission
	Space             func(context.Context, uint64) error
	Visible           func(context.Context, command.LineRange) error
	PrepareVisibility func(context.Context, LineDraft, *command.LinePlan) (publish func(context.Context) error, abort func(context.Context) error, failure error)
}

// ExecuteLineCommands выполняет весь marks на expected revision одной group Go
// истории. ctx/opts ограничивают подготовку/ресурсы. Ошибка формы/ReadOnly/скрытого
// range/подготовки не меняет root/history; X/XX вызывают только derived visibility.
func (e *Editor) ExecuteLineCommands(ctx context.Context, expected document.Revision, marks []command.LineMark, group uint64, opts LineCommandOptions) (failure error) {
	if ctx == nil || e == nil || e.Document == nil || opts.Admit == nil || len(marks) == 0 {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Document.Snapshot().Revision != expected {
		return document.ErrStale
	}
	mutates := false
	for _, mark := range marks {
		kind, _, err := command.ParseLineMark(ctx, mark.Text)
		if err != nil {
			return err
		}
		switch kind {
		case "X", "XX":
		default:
			mutates = true
		}
	}
	if mutates {
		if err := e.Writable(expected); err != nil {
			return err
		}
		if group == 0 || opts.Space == nil {
			return ErrInvalid
		}
	}
	if uint64(len(marks)) > (math.MaxUint64-(256<<10))/2048 {
		return document.ErrOverflow
	}
	release, err := opts.Admit(ctx, uint64(len(marks))*2048+256<<10)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrInvalid
	}
	defer release()
	coordinates, err := e.collectLineCoordinates(ctx, marks, mutates)
	if err != nil {
		return err
	}
	plan, err := command.PlanLines(ctx, coordinates.lines, marks, opts.Admit)
	if err != nil {
		return err
	}
	defer plan.Close()
	if len(plan.Excluded) > 0 && opts.PrepareVisibility == nil {
		return ErrInvalid
	}
	if e.View.Snapshot().FilterID != 0 && plan.Mutates && opts.Visible == nil {
		return ErrInvalid
	}
	for _, span := range plan.Touched {
		if opts.Visible != nil {
			if err = opts.Visible(ctx, span); err != nil {
				return err
			}
		}
	}
	cursorEncoded, cursorLine, err := coordinates.plannedCursor(plan)
	if err != nil {
		return err
	}
	var publish, abort func(context.Context) error
	published := false
	defer func() {
		if !published && abort != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			failure = errors.Join(failure, abort(cleanup))
		}
	}()
	prepare := func(ctx context.Context, root *document.Root, catalogue *document.StoreCatalogue, revision document.Revision) error {
		if opts.PrepareVisibility == nil {
			return nil
		}
		var err error
		cursor, positionError := root.PositionAtStoredOffset(ctx, cursorEncoded)
		if positionError != nil {
			return positionError
		}
		publish, abort, err = opts.PrepareVisibility(ctx, LineDraft{Root: root, Catalogue: catalogue, Revision: revision, Pages: e.Pages.Stats().Pages, Cursor: cursor, CursorLine: cursorLine, CursorRaw: cursorEncoded}, plan)
		if err != nil {
			return err
		}
		if publish == nil || abort == nil {
			return ErrInvalid
		}
		return nil
	}
	if !plan.Mutates {
		if err = prepare(ctx, e.Root, e.Catalogue, expected); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if publish != nil {
			if err = publish(ctx); err != nil {
				return err
			}
		}
		published = true
		return nil
	}
	if _, err = plan.Measure(ctx, coordinates.endingBytes, coordinates.measure, opts.Space); err != nil {
		return err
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
			failure = errors.Join(failure, prepared.Abort())
		}
	}()
	if opts.PrepareVisibility != nil {
		prepared.beforeCommit = func(ctx context.Context, root *document.Root, catalogue *document.StoreCatalogue) error {
			revision, err := expected.Next()
			if err != nil {
				return err
			}
			return prepare(ctx, root, catalogue, revision)
		}
	}
	emit := func(data []byte) error { return prepared.appendExact(ctx, data) }
	repeatCache := make([]byte, 64<<10)
	for index, segment := range plan.Segments {
		var span document.DocRange
		ending := e.Root.Format().InsertionEOL
		if !segment.Blank {
			var err error
			span, ending, err = coordinates.span(ctx, e, segment.First, segment.Last)
			if err != nil {
				return err
			}
			if ending == "" {
				ending = e.Root.Format().InsertionEOL
			}
		}
		separator := []byte(lineEndingText(ending))
		if segment.Blank {
			for i := range repeatCache {
				repeatCache[i] = separator[i%len(separator)]
			}
			records := segment.Repeat
			if index == len(plan.Segments)-1 {
				records--
			}
			for records > 0 {
				if err = ctx.Err(); err != nil {
					return err
				}
				count := min(records, uint64(len(repeatCache)/len(separator)))
				if err = emit(repeatCache[:count*uint64(len(separator))]); err != nil {
					return err
				}
				records -= count
			}
			continue
		}
		// Короткая R-строка читается один раз; число копий не превращается в
		// миллион Open/Read/Close RPC. Тот же 64 КиБ buffer переиспользуется.
		cached := false
		used := 0
		if segment.Repeat > 1 {
			first, last := coordinates.rows[segment.First], coordinates.rows[segment.Last]
			if last.utf8End >= first.utf8Start && last.utf8End-first.utf8Start <= uint64(len(repeatCache)) {
				if err = e.StreamUTF8(ctx, span, func(data []byte) error {
					if len(data) > len(repeatCache)-used {
						return ErrInvalid
					}
					used += copy(repeatCache[used:], data)
					return nil
				}); err != nil {
					return err
				}
				cached = true
			}
		}
		for repeat := uint64(0); repeat < segment.Repeat; repeat++ {
			if err = ctx.Err(); err != nil {
				return err
			}
			if cached {
				if used > 0 {
					if err = emit(repeatCache[:used]); err != nil {
						return err
					}
				}
			} else {
				if err = e.StreamUTF8(ctx, span, emit); err != nil {
					return err
				}
			}
			if index < len(plan.Segments)-1 || repeat < segment.Repeat-1 {
				if err = emit(separator); err != nil {
					return err
				}
			}
		}
	}
	if err = prepared.Commit(ctx); err != nil {
		return err
	}
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	cursor, err := e.Root.PositionAtStoredOffset(commit, cursorEncoded)
	if err != nil {
		return err
	}
	current := e.View.Snapshot()
	current.Cursor = cursor
	current.Viewport = cursor
	current.Selection = view.Selection{}
	if err = e.View.Apply(current.Revision, current); err != nil {
		return err
	}
	if publish != nil {
		// После известного WAL Commit отмена не объявляется откатом: derived publish
		// завершается отдельным bounded context и сообщает фактический native исход.
		if err = publish(commit); err != nil {
			return err
		}
	}
	published = true
	return nil
}
