package app

import (
	"context"
	"encoding/json"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// errFoundLocal прекращает только текущий поток после первого доказанного совпадения.
var errFoundLocal = errors.New("совпадение найдено")

// FindNext ищет request в неизменном текущем root Editor. ctx управляет чтением
// и отменой. Возвращает глобальный DocRange, found=false при достижении EOF без
// автоматического wrap либо ошибку декодирования/I/O/контекста; текст не меняется.
func (e *Editor) FindNext(ctx context.Context, request search.Request) (span document.DocRange, found bool, failure error) {
	whole, err := e.WholeRange(ctx)
	if err != nil {
		return span, false, err
	}
	var hit search.Match
	err = search.Scan(ctx, func(emit func([]byte) error) error { return e.StreamUTF8(ctx, whole, emit) }, request, func(m search.Match) error { hit = m; return errFoundLocal })
	if errors.Is(err, errFoundLocal) {
		span, err = e.MapUTF8Range(ctx, hit.Start, hit.End)
		return span, err == nil, err
	}
	return span, false, err
}

// localFindDialog — owned JSON ответа поиска; текст не попадает в диагностику.
type localFindDialog struct {
	Pattern       string `json:"pattern"`
	Replacement   string `json:"replacement"`
	CaseSensitive bool   `json:"case"`
	WholeWord     bool   `json:"word"`
}

// findAction обслуживает Find/Next/Replace, сохраняя query только в документе.
func (o *desktopOwner) findAction(ctx context.Context, r *desktopRecord, action uint64) error {
	if action != qt.FindNextAction || r.find.Pattern == "" {
		kind := uint64(7)
		if action == qt.ReplaceAction {
			kind = 8
		}
		choice, text, err := o.prompt(ctx, r, kind, r.find.Pattern)
		if err != nil {
			return err
		}
		if choice == 0 {
			return nil
		}
		var response localFindDialog
		if err = json.Unmarshal([]byte(text), &response); err != nil {
			return search.ErrInvalid
		}
		if response.Pattern == "" {
			return search.ErrInvalid
		}
		r.find = search.Request{Pattern: response.Pattern, CaseSensitive: response.CaseSensitive, WholeWord: response.WholeWord}
		if action == qt.ReplaceAction {
			lease, admitErr := o.admitPattern(ctx, r.find.Pattern, response.Replacement)
			if admitErr != nil {
				return admitErr
			}
			defer lease.Release()
			if err = r.editor.ReplaceAll(ctx, r.editor.Document.Snapshot().Revision, r.find, response.Replacement, o.operation); err != nil {
				return err
			}
			return o.project(ctx, r)
		}
	}
	lease, err := o.admitPattern(ctx, r.find.Pattern, "")
	if err != nil {
		return err
	}
	defer lease.Release()
	state := r.editor.View.Snapshot()
	offset, err := r.editor.utf8Offset(ctx, state.Cursor)
	if err != nil {
		return err
	}
	request := r.find
	request.From = offset
	span, found, err := r.editor.FindNext(ctx, request)
	if err != nil {
		return err
	}
	if !found {
		_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Совпадений до конца документа нет. Для поиска с начала переместите курсор в начало."))
		return err
	}
	state.Selection = view.Selection{Active: true, Range: span}
	state.Cursor = span.End
	if !r.full {
		state.Viewport = span.Start
	}
	if err = r.editor.View.Apply(state.Revision, state); err != nil {
		return err
	}
	if !r.full {
		return o.project(ctx, r)
	}
	return o.restoreSelection(ctx, r)
}

// admitPattern учитывает rune/KMP tables, позиции, pending prefix и рабочую
// порцию до материализации образца. Граница зависит от доступной RAM, не длины
// документа или искусственного максимума запроса.
func (o *desktopOwner) admitPattern(ctx context.Context, pattern, replacement string) (*worker.MemoryLease, error) {
	if uint64(len(pattern)) > math.MaxUint64/40 || uint64(len(replacement)) > math.MaxUint64/4 {
		return nil, worker.ErrNoMemory
	}
	bytes, err := document.Add64(40*uint64(len(pattern)), 4*uint64(len(replacement)))
	if err != nil {
		return nil, err
	}
	bytes, err = document.Add64(bytes, 2<<20)
	if err != nil {
		return nil, err
	}
	measurement, err := o.reserve(ctx, false)
	if err != nil {
		return nil, err
	}
	measurement.Release()
	return o.governor.Reserve(ctx, worker.BulkRole, worker.Editing, worker.PeakEstimate{Known: true, GoBuffers: bytes}, time.Now())
}
