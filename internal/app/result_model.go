package app

import (
	"context"
	"fmt"

	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// ResultPageReader строит bounded native preview из опубликованного disk prefix.
// Один reader использует отдельные readonly Viewport backends; Bulk может искать
// дальше или выполнять непрерываемый regexp, не блокируя чтение панели.
type ResultPageReader struct {
	// Store/Ledger открыты на одной совместно опубликованной границе USR1.
	Store  *result.Store
	Ledger *result.Ledger
}

// Page читает count≤128 результатов с first, формирует UTF-8 preview/highlights
// и кодирует LE payload для state. ctx ограничивает controlled I/O. Возвращает
// payload либо ошибку версии/CRC/ресурса; слишком длинные пути уменьшают порцию,
// но не число строк набора. Весь метод выполняется вне GUI/desktop actor.
func (r ResultPageReader) Page(ctx context.Context, state qt.ResultsState, first uint64, count uint32) ([]byte, error) {
	if ctx == nil || r.Store == nil || r.Ledger == nil || count == 0 || count > 128 || first > state.Rows {
		return nil, result.ErrInvalid
	}
	identity, boundary, ledger := r.Store.Identity(), r.Store.Boundary(), r.Ledger.Boundary()
	if r.Ledger.Identity() != identity || state.ID != identity.SetID || state.Generation != identity.Generation || state.Rows != boundary.Rows || state.Matches != boundary.Matches || state.Sources != ledger.Sources || state.Skips != ledger.Skips {
		return nil, result.ErrCorrupt
	}
	rows, err := r.Store.ReadPage(ctx, first, count)
	if err != nil {
		return nil, err
	}
	previews := make([]qt.ResultsRow, 0, len(rows))
	var previous result.SourceRecord
	size := uint64(48)
	for i, row := range rows {
		if row.SourceID != previous.ID {
			previous, err = r.Ledger.ReadSource(ctx, row.SourceID)
			if err != nil {
				return nil, err
			}
		}
		if !sameScopeVersion(previous.Target.Version, row.Version) {
			return nil, result.ErrCorrupt
		}
		preview, err := r.Store.ReadPreview(ctx, row)
		if err != nil {
			return nil, err
		}
		name := previous.DisplayName
		if name == "" {
			name = previous.Target.Path
		}
		if name == "" {
			name = fmt.Sprintf("Документ %d", row.Version.DocumentID)
		}
		needed := uint64(48 + len(name) + len(preview.Text) + len(preview.Highlights)*8)
		if needed > qt.MaxPayloadBytes-size {
			if len(previews) == 0 {
				return nil, result.ErrInvalid
			}
			break
		}
		item := qt.ResultsRow{Row: first + uint64(i), SourceID: row.SourceID, Line: row.SourceLine, Matches: row.MatchRangesRef.Count, Source: name, Text: preview.Text, Truncated: preview.Truncated, Highlights: make([]qt.ResultsHighlight, len(preview.Highlights))}
		for j, span := range preview.Highlights {
			item.Highlights[j] = qt.ResultsHighlight{Start: span.Start, End: span.End}
		}
		previews = append(previews, item)
		size += needed
	}
	return qt.ResultsPagePayload(state, first, previews)
}
