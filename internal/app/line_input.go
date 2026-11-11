package app

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopExecuteLineCommands адресует один frozen native batch, не текст в queue.
const desktopExecuteLineCommands uint64 = 1<<63 | 7

// executeLineInput допускает native/Go копии до чтения, затем проверяет весь набор.
func (o *desktopOwner) executeLineInput(ctx context.Context, job desktopJob) (event DesktopEvent, failure error) {
	event = DesktopEvent{Kind: "LineCommandsApplied", DocumentID: document.DocumentID(job.document)}
	outcome := uint64(2)
	var lease *worker.MemoryLease
	defer func() {
		message := ""
		if failure != nil {
			message = lineCommandNotice(failure)
		}
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		_, err := o.client.Call(cleanup, qt.Request{Kind: qt.LineResolveCommand, Arg0: job.commandToken, Arg1: outcome}, []byte(message))
		// Native frozen bytes освобождаются раньше кредита. Неизвестный ACK
		// удерживает кредит до session Clear, даже если фактический Resolve успел.
		if lease != nil {
			if err == nil || qt.IsStatus(err, qt.StaleHandle) {
				lease.Release()
			} else {
				o.heldLineInputs = append(o.heldLineInputs, lease)
			}
		}
		failure = errors.Join(failure, err)
	}()
	upper, count := job.commandUpper, job.commandBlocks
	if job.commandToken == 0 || upper > uint64(math.MaxInt)-(2<<20) || upper > (math.MaxUint64-(2<<20))/3 || count == 0 || count > upper/32 || count > (math.MaxUint64-(2<<20)-upper*3)/512 {
		return event, ErrInvalid
	}
	r := o.records[event.DocumentID]
	if r == nil || r.handle != job.view || r.revision != job.revision || r.generation != job.generation {
		return event, document.ErrStale
	}
	credit := upper*3 + count*512 + 2<<20
	var err error
	lease, err = o.admitSearchQuery(ctx, credit)
	if err != nil {
		return event, err
	}
	ack, err := o.client.Call(ctx, qt.Request{Kind: qt.LineGrantCommand, Arg0: job.commandToken, Arg1: credit}, nil)
	if err != nil {
		return event, err
	}
	if ack.Arg0 == 0 || ack.Arg0 > upper {
		return event, ErrInvalid
	}
	text, err := o.readLineBatch(ctx, job.commandToken, ack.Arg0)
	if err != nil {
		return event, err
	}
	marks, err := decodeLineBatch(ctx, text, count)
	if err != nil {
		return event, err
	}
	outcome = 1
	memory := &structuredBudget{admit: o.structuredAdmission}
	defer func() { failure = errors.Join(failure, memory.close()) }()
	if r.editor == nil || r.pendingProjection {
		for _, mark := range marks {
			kind, _, err := command.ParseLineMark(ctx, mark.Text)
			if err != nil {
				return event, err
			}
			if kind != "X" && kind != "XX" {
				return event, document.ErrReadOnly
			}
		}
		lines, err := o.sourceLogicalLines(ctx, r)
		if err != nil {
			return event, err
		}
		plan, err := command.PlanLines(ctx, lines, marks, memory.reserve)
		if err != nil {
			return event, err
		}
		defer plan.Close()
		if err = o.filterRequestAction(ctx, r, qt.ExcludeAction, &filterDirect{predicate: view.LinePredicate{Pattern: "line ranges", CaseSensitive: true}, excludeRanges: plan.Excluded}); err != nil {
			return event, err
		}
	} else {
		if err = o.capture(ctx, r, nil); err != nil {
			return event, err
		}
		o.active = event.DocumentID
		err = o.withCommandInput(ctx, r, func() error {
			group, err := r.editor.History.NextGroupID(ctx)
			if err != nil {
				return err
			}
			options := LineCommandOptions{Admit: memory.reserve, Space: func(ctx context.Context, bytes uint64) error {
				if bytes > math.MaxInt64 {
					return platform.ErrDiskSpace
				}
				needed, err := document.Add64(bytes, bytes/16+16<<20)
				if err != nil {
					return err
				}
				observed, err := o.state.Space(ctx)
				if err != nil {
					return err
				}
				if needed > observed.AvailableBytes {
					return platform.ErrDiskSpace
				}
				return nil
			}, Visible: func(ctx context.Context, span command.LineRange) error { return o.visibleLineRange(ctx, r, span) }, PrepareVisibility: func(ctx context.Context, draft LineDraft, plan *command.LinePlan) (func(context.Context) error, func(context.Context) error, error) {
				return o.prepareLineVisibility(ctx, r, draft, plan)
			}}
			if r.filter != nil {
				r.filter.reveal = false
			}
			if err = r.editor.ExecuteLineCommands(ctx, r.editor.Document.Snapshot().Revision, marks, group, options); err != nil {
				return err
			}
			commit, cancel := worker.Detached(ctx)
			defer cancel()
			state := r.editor.Document.Snapshot()
			if r.revision != uint64(state.Revision) || r.root != state.RootID {
				if err = o.project(commit, r); err != nil {
					return err
				}
				return o.tabState(commit, r)
			}
			return o.tabState(commit, r)
		})
		if err != nil {
			return event, err
		}
	}
	outcome = 0
	return event, nil
}

// readLineBatch проверяет непрерывный byte cursor и точный EOF каждого chunk.
func (o *desktopOwner) readLineBatch(ctx context.Context, token, size uint64) (string, error) {
	var builder strings.Builder
	builder.Grow(int(size))
	cursor := uint64(0)
	for {
		event, err := o.client.Call(ctx, qt.Request{Kind: qt.LineReadCommand, Arg0: token, Arg1: cursor}, nil)
		if err != nil {
			return "", err
		}
		data, err := searchReplyBytes(event)
		if err != nil {
			return "", err
		}
		if event.Arg1 > 1 || event.Arg0 <= cursor || event.Arg0 > size || event.Arg0-cursor != uint64(len(data)) || len(data) > 64<<10 {
			return "", ErrInvalid
		}
		builder.Write(data)
		cursor = event.Arg0
		if event.Arg1 == 1 {
			if cursor != size || !utf8.ValidString(builder.String()) {
				return "", ErrInvalid
			}
			return builder.String(), nil
		}
	}
}

// decodeLineBatch разбирает frozen ASCII line ID / UTF-8 field без shell/инъекций.
func decodeLineBatch(ctx context.Context, text string, count uint64) ([]command.LineMark, error) {
	if count > uint64(math.MaxInt) {
		return nil, ErrInvalid
	}
	marks := make([]command.LineMark, 0, int(count))
	for text != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := strings.IndexByte(text, '\n')
		if end < 0 {
			return nil, command.ErrLinePlan
		}
		row := text[:end]
		text = text[end+1:]
		tab := strings.IndexByte(row, '\t')
		if tab < 1 {
			return nil, command.ErrLinePlan
		}
		line, err := strconv.ParseUint(row[:tab], 10, 64)
		if err != nil || line == 0 || uint64(len(marks)) >= count {
			return nil, command.ErrLinePlan
		}
		marks = append(marks, command.LineMark{Line: line, Text: row[tab+1:]})
	}
	if uint64(len(marks)) != count {
		return nil, command.ErrLinePlan
	}
	return marks, nil
}

// visibleLineRange проверяет все исходные строки включая нулевую длину EOF line.
func (o *desktopOwner) visibleLineRange(ctx context.Context, r *desktopRecord, span command.LineRange) (failure error) {
	if r.filter == nil {
		return nil
	}
	f := r.filter
	if err := f.openMasks(ctx, o.pool, o.options.StatePath); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		failure = errors.Join(failure, f.close(cleanup))
	}()
	if span.First == 0 || span.Last < span.First || span.Last > f.visible.Stats().Lines {
		return command.ErrLinePlan
	}
	before, err := f.visible.Rank(ctx, span.First-1)
	if err != nil {
		return err
	}
	after, err := f.visible.Rank(ctx, span.Last)
	if err != nil {
		return err
	}
	// Скрытые строки в диапазоне не отклоняют команду: она выполняется над всем
	// диапазоном, а prepareLineVisibility раскрывает строки снятием фильтра.
	if after < before || after-before != span.Last-span.First+1 {
		f.reveal = true
	}
	return nil
}

// lineCommandNotice не выводит пользовательские поля или исходный error/path.
func lineCommandNotice(err error) string {
	if errors.Is(err, command.ErrLinePlan) {
		return "Набор отклонён: проверьте исходные номера, положительные counts, пары DD/CC/MM/XX, цель A/B и пересечения. Формы: I/In, D/Dn, R/Rn, X, DD, CC, MM, XX, A, B."
	}
	return commandNotice(err)
}
