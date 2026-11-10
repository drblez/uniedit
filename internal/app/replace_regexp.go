package app

import (
	"context"
	"errors"
	"io"
	"math"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// RegexpLineScanner подтверждает все captures одной строки до первого emit.
// Реальная реализация изолирует compile/match в Bulk worker с ComputeGate.
type RegexpLineScanner interface {
	// ScanCaptures читает всю line без EOL. ctx задаёт отмену, emit заимствует
	// captures до возврата; ошибка запрещает Commit всей замены.
	ScanCaptures(ctx context.Context, line search.PreparedLine, emit func(search.LineMatch) error) error
}

// streamReplacementRange читает полный range проекции строки, сохраняя границы
// единиц проекции в encoding корня.
func streamReplacementRange(ctx context.Context, encoding document.Encoding, line search.PreparedLine, first, last uint64, buffer []byte, emit func([]byte) error) error {
	if first > last || last > line.Bytes {
		return search.ErrInvalid
	}
	if first == last {
		return ctx.Err()
	}
	if len(buffer) == 0 {
		return search.ErrInvalid
	}
	for first < last {
		count := min(last-first, uint64(len(buffer)))
		n, err := line.ReadAt(ctx, buffer[:count], first)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if uint64(n) != count {
			return io.ErrUnexpectedEOF
		}
		end := min(n, 64<<10)
		// Порция могла закончиться посреди единицы проекции. Отступаем к её началу
		// не дальше 3 байтов и прочитаем её целиком следующей порцией. Проекция
		// может содержать недопустимые байты, поэтому ни поиск начала руны, ни
		// utf8.Valid здесь не применимы: на серии байтов продолжения первый не
		// находит начала, второй отвергает корректный вход.
		if uint64(end) < last-first {
			end = source.UnitBoundary(encoding, buffer[:n], end)
		}
		if err = emit(buffer[:end]); err != nil {
			return err
		}
		first += uint64(end)
	}
	return nil
}

// ReplaceRegexp подготавливает весь root expected revision и применяет одной
// транзакцией/undo group. ctx ограничивает I/O/worker/отмену; input — pinned
// буфер той же DocumentID/RootID/revision, scanner подтверждает captures, replacement
// уже проверил все ссылки групп, group ненулевой. Возвращает ошибку без частичного
// изменения root/dirty/истории; результат готовится на диске, исходные EOL сохранены.
func (e *Editor) ReplaceRegexp(ctx context.Context, expected document.Revision, input search.JobInput, scanner RegexpLineScanner, replacement *search.Replacement, group uint64) (failure error) {
	if e == nil || ctx == nil || input.Scan == nil || input.Verify == nil || scanner == nil || replacement == nil {
		return search.ErrInvalid
	}
	state := e.Document.Snapshot()
	if state.Revision != expected || input.Version.Source != nil || input.Version.DocumentID != state.ID || input.Version.RootID != e.Root.ID() || input.Version.Revision != expected {
		return document.ErrStale
	}
	if err := input.Verify(ctx); err != nil {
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
	var matches uint64
	err = input.Scan(ctx, nil, nil, func(line search.PreparedLine) error {
		var consumed uint64
		// Один read buffer на строку, а не новая аллокация 64 КиБ на каждую
		// capture: частый короткий шаблон не создаёт гигабайты мусора для GC.
		buffer := make([]byte, int(min(line.Bytes, (64<<10)+utf8.UTFMax)))
		copyRange := func(first, last uint64) error {
			return streamReplacementRange(ctx, e.Root.Format().Encoding, line, first, last, buffer, func(data []byte) error { return prepared.appendExact(ctx, data) })
		}
		if err := scanner.ScanCaptures(ctx, line, func(hit search.LineMatch) error {
			if hit.Match.Start < consumed || hit.Match.End < hit.Match.Start || hit.Match.End > line.Bytes || len(hit.Captures) == 0 || hit.Captures[0].Start < 0 || uint64(hit.Captures[0].Start) != hit.Match.Start || uint64(hit.Captures[0].End) != hit.Match.End {
				return search.ErrInvalid
			}
			if err := copyRange(consumed, hit.Match.Start); err != nil {
				return err
			}
			if err := replacement.Emit(ctx, hit.Captures, line.Bytes, func(data []byte) error { return prepared.Append(ctx, data) }, copyRange); err != nil {
				return err
			}
			if matches == math.MaxUint64 {
				return search.ErrResource
			}
			matches++
			consumed = hit.Match.End
			return nil
		}); err != nil {
			return err
		}
		if err := copyRange(consumed, line.Bytes); err != nil {
			return err
		}
		var ending []byte
		switch line.EOL {
		case "":
		case document.LF:
			ending = []byte("\n")
		case document.CR:
			ending = []byte("\r")
		case document.CRLF:
			ending = []byte("\r\n")
		default:
			return search.ErrInvalid
		}
		if len(ending) > 0 {
			return prepared.appendExact(ctx, ending)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err = input.Verify(ctx); err != nil {
		return err
	}
	if matches == 0 {
		return prepared.Abort()
	}
	return prepared.Commit(ctx)
}

// replaceQueryAction применяет явный literal/regexp режим общего диалога ко
// всему pinned текущему root, независимо от native окна/выделения/свёртывания.
func (o *desktopOwner) replaceQueryAction(ctx context.Context, r *desktopRecord) (failure error) {
	query, accepted, err := o.promptSearchMode(ctx, r, 2)
	if err != nil || !accepted {
		return err
	}
	return o.replaceOwnedQuery(ctx, r, query)
}

// replaceOwnedQuery выполняет тот же whole-root action для диалога и command.
// query.memory передаётся в findQuery при успехе либо освобождается при отказе.
func (o *desktopOwner) replaceOwnedQuery(ctx context.Context, r *desktopRecord, query nativeSearchQuery) (failure error) {
	transferred := false
	defer func() {
		if !transferred && query.memory != nil {
			query.memory.Release()
		}
	}()
	if query.Action != "replace" || query.Scope != 1 {
		return search.ErrInvalid
	}
	// После исчезновения modal query пользователь снова видит редактор. Замораживаем
	// producer до snapshot: уже начатый native edit даёт Busy до BeginEdit, а новый
	// не может пересечь whole-root Commit со старой revision.
	frozen := o.request(r, qt.InputAdmissionCommand)
	ack, err := o.client.Call(ctx, frozen, nil)
	if err != nil {
		return err
	}
	if ack.Arg0 > 1 {
		return ErrInvalid
	}
	expected := r.editor.Document.Snapshot().Revision
	projected := false
	defer func() {
		if projected || r.editor.Document.Snapshot().Revision != expected || r.revision != frozen.ExpectedRevision || r.generation != frozen.WindowGeneration {
			return
		}
		if ack.Arg0 == 1 && session.ObserveProtection(r.editor.Log.Snapshot(), time.Now()).BlockInput {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		frozen.Arg0 = ack.Arg0
		_, err := o.client.Call(cleanup, frozen, nil)
		failure = errors.Join(failure, err)
	}()
	c, err := o.ensureSearches(ctx)
	if err != nil {
		return err
	}
	query.CurrentDocument = r.source.Document.Snapshot().ID
	err = o.withSearchScanner(ctx, c, query, func(scanner *SearchScanner, scratch *worker.RemoteFile) (failure error) {
		if !query.Regexp {
			group, err := r.editor.History.NextGroupID(ctx)
			if err != nil {
				return err
			}
			return r.editor.ReplaceAll(ctx, r.editor.Document.Snapshot().Revision, search.Request{Pattern: query.Pattern, CaseSensitive: query.CaseSensitive, WholeWord: query.WholeWord}, query.Replacement, group)
		}
		plan, err := scanner.Replacement(ctx, query.Replacement)
		if err != nil {
			return err
		}
		defer plan.Close()
		_, snapshots, err := o.captureSearch(ctx, query)
		if err != nil {
			return err
		}
		defer c.releasePins(&desktopSearchSet{snapshots: snapshots})
		snapshot, ok := snapshots[query.CurrentDocument]
		if !ok || snapshot.pin == nil {
			return document.ErrStale
		}
		input, err := OpenSearchRoot(ctx, c.pool, c.path, snapshot.root, scratch)
		if input != nil {
			defer func() {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				failure = errors.Join(failure, input.Close(cleanup))
			}()
		}
		if err != nil {
			return err
		}
		group, err := r.editor.History.NextGroupID(ctx)
		if err != nil {
			return err
		}
		return r.editor.ReplaceRegexp(ctx, snapshot.root.Version.Revision, input.Input, scanner, plan, group)
	})
	if err != nil {
		return err
	}
	if err = o.project(ctx, r); err != nil {
		return err
	}
	projected = true
	r.releaseSearchQuery()
	query.Action = "next"
	r.findQuery = &query
	transferred = true
	r.findEmptyRevision = 0
	_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Замена всего текущего документа завершена. Отменить её можно одним Undo."))
	return err
}
