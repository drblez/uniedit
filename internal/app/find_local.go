package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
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
	matcher, err := search.NewMatcher(ctx, search.SearchRequest{Pattern: request.Pattern, CaseSensitive: request.CaseSensitive, WholeWord: request.WholeWord}, func(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() })
	if err != nil {
		return span, false, err
	}
	defer matcher.Close()
	err = matcher.ScanStream(ctx, func(emit func([]byte) error) error { return e.StreamUTF8(ctx, whole, emit) }, func(m search.Match) error {
		if m.Start < request.From {
			return nil
		}
		hit = m
		return errFoundLocal
	})
	if errors.Is(err, errFoundLocal) {
		span, err = e.MapUTF8Range(ctx, hit.Start, hit.End)
		return span, err == nil, err
	}
	return span, false, err
}
