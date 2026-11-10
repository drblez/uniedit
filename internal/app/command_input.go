package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopExecuteCommand — internal action actor, не пользовательский action ID.
const desktopExecuteCommand uint64 = 1<<63 | 6

// executeCommandInput принимает единственный frozen native token, допускает
// копии до чтения и проверяет полную грамматику перед любым общим app action.
func (o *desktopOwner) executeCommandInput(ctx context.Context, job desktopJob) (event DesktopEvent, failure error) {
	event = DesktopEvent{Kind: "CommandExecuted", DocumentID: document.DocumentID(job.document)}
	outcome := uint64(2)
	var lease *worker.MemoryLease
	message := ""
	defer func() {
		if failure != nil {
			message = commandNotice(failure)
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, err := o.client.Call(cleanup, qt.Request{Kind: qt.CommandResolveCommand, Arg0: job.commandToken, Arg1: outcome}, []byte(message))
		// Native frozen bytes освобождаются раньше кредита. Неизвестный ACK
		// удерживает кредит до session Clear, даже если фактический Resolve успел.
		if lease != nil {
			if err == nil || qt.IsStatus(err, qt.StaleHandle) {
				lease.Release()
			} else {
				o.heldCommandInputs = append(o.heldCommandInputs, lease)
			}
		}
		failure = errors.Join(failure, err)
	}()
	if job.commandToken == 0 || job.commandUpper%4 != 0 || job.commandUpper > uint64(math.MaxInt)-(2<<20) || job.commandUpper > (math.MaxUint64-(2<<20))/3 || job.commandBlocks == 0 || job.commandBlocks > job.commandUpper/4+1 || job.commandBlocks > (math.MaxUint64-(2<<20)-job.commandUpper*3)/256 {
		return event, ErrInvalid
	}
	r := o.records[document.DocumentID(job.document)]
	if r == nil {
		if job.document != 0 || job.view != 0 || job.revision != 0 || job.generation != 0 {
			return event, document.ErrStale
		}
	} else if r.handle != job.view || r.revision != job.revision || r.generation != job.generation {
		return event, document.ErrStale
	}
	credit := job.commandUpper*3 + job.commandBlocks*256 + 2<<20
	var err error
	lease, err = o.admitSearchQuery(ctx, credit)
	if err != nil {
		return event, err
	}
	if _, err = o.client.Call(ctx, qt.Request{Kind: qt.CommandGrantCommand, Arg0: job.commandToken, Arg1: credit}, nil); err != nil {
		return event, err
	}
	text, err := o.readCommand(ctx, job)
	if err != nil {
		return event, err
	}
	admission := func(ctx context.Context, bytes uint64) (func(), error) {
		memory, err := o.admitSearchQuery(ctx, bytes)
		if err != nil {
			return nil, err
		}
		return memory.Release, nil
	}
	if o.commandHistory == nil {
		o.commandHistory, err = command.NewHistory(admission)
		if err != nil {
			return event, err
		}
	}
	if err = o.commandHistory.Append(ctx, text); err != nil {
		return event, err
	}
	outcome = 1
	parsed, err := command.Parse(ctx, text, admission)
	if err != nil {
		return event, err
	}
	if err = o.executeTypedCommand(ctx, r, parsed); err != nil {
		return event, err
	}
	if r != nil && r.filter != nil {
		event.SearchRows = r.filter.visible.Stats().Visible
	}
	outcome = 0
	return event, nil
}

// readCommand копирует ≤64 КиБ owned UTF-8 chunks в заранее admitted builder.
// UTF-16 cursor/EOF проверяются до append, чужой/пустой прогресс не зацикливается.
func (o *desktopOwner) readCommand(ctx context.Context, job desktopJob) (string, error) {
	var builder strings.Builder
	builder.Grow(int(job.commandUpper))
	cursor := uint64(0)
	for {
		ack, err := o.client.Call(ctx, qt.Request{Kind: qt.CommandReadCommand, Arg0: job.commandToken, Arg1: cursor}, nil)
		if err != nil {
			return "", err
		}
		data, err := searchReplyBytes(ack)
		if err != nil {
			return "", err
		}
		if ack.Arg1 > 1 || ack.Arg0 < cursor || ack.Arg0 > job.commandUpper/4 || ack.Arg0 == cursor && ack.Arg1 == 0 || len(data) > 64<<10 || !utf8.Valid(data) || uint64(len(data)) > job.commandUpper-uint64(builder.Len()) {
			return "", ErrInvalid
		}
		builder.Write(data)
		cursor = ack.Arg0
		if ack.Arg1 == 1 {
			if cursor != job.commandUpper/4 {
				return "", ErrInvalid
			}
			return builder.String(), nil
		}
	}
}

// commandNotice выводит только фиксированную причину/численную позицию, не текст
// команды, параметры regexp, paths или исходную ошибку пользовательского ввода.
func commandNotice(err error) string {
	var syntax *command.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Sprintf("Неверная команда, позиция %d.", syntax.Offset+1)
	}
	if errors.Is(err, command.ErrSyntax) {
		return "Неверная команда или форма аргументов."
	}
	if errors.Is(err, document.ErrReadOnly) {
		return "Документ открыт только для чтения."
	}
	if errors.Is(err, context.Canceled) {
		return "Команда отменена."
	}
	return desktopNotice(err)
}
