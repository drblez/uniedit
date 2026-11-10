package result

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"math"
	"unicode/utf8"
)

// ErrStaleContext запрещает приписывать соседей версии найденной строки при
// изменившемся источнике. Готовая immutable выдача при этом остаётся доступной.
var ErrStaleContext = errors.New("соседи недоступны: версия источника не подтверждена")

// ContextLine — ограниченный preview соседней исходной строки подтверждённой версии.
type ContextLine struct {
	// Line — исходный номер с 1; Version должна точно совпадать с ResultRow.Version.
	Line    uint64
	Version search.SearchVersion
	// Text — UTF-8 preview; Truncated явно отмечает скрытый хвост.
	Text      []byte
	Truncated bool
}

// ContextProvider читает только требуемых соседей, проверив версию до/после I/O.
// ctx ограничивает работу, row — immutable исходная запись, before/after — counts.
// emit заимствует preview до возврата; ошибка прекращает работу без публикации.
type ContextProvider func(context.Context, ResultRow, uint64, uint64, func(ContextLine) error) error

// Neighbours возвращает одну bounded страницу (сумма before/after≤128) соседей.
// ctx — срок, row — версия результата, provider — проверяемый источник. Новые
// версии, дубли/непорядок и строки за пределами запроса дают ErrStaleContext;
// никакие частичные данные не возвращаются при ошибке.
func Neighbours(ctx context.Context, row ResultRow, before, after uint64, provider ContextProvider) ([]ContextLine, error) {
	if ctx == nil || provider == nil || row.SourceLine == 0 || before > 128 || after > 128-before || after > math.MaxUint64-row.SourceLine {
		return nil, ErrInvalid
	}
	first := row.SourceLine - min(before, row.SourceLine-1)
	last := row.SourceLine + after
	output := make([]ContextLine, 0, int(before+after))
	var previous uint64
	err := provider(ctx, row, before, after, func(line ContextLine) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if line.Line < first || line.Line > last || line.Line == row.SourceLine || line.Line <= previous || len(line.Text) > PreviewBytes || !utf8.Valid(line.Text) || !equalResultVersion(row.Version, line.Version) {
			return ErrStaleContext
		}
		previous = line.Line
		line.Text = append([]byte(nil), line.Text...)
		output = append(output, line)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return output, nil
}

// equalResultVersion сравнивает значения SourceVersion, не адреса указателей.
func equalResultVersion(a, b search.SearchVersion) bool {
	if a.DocumentID != b.DocumentID || a.RootID != b.RootID || a.Revision != b.Revision || (a.Source == nil) != (b.Source == nil) {
		return false
	}
	return a.Source == nil || *a.Source == *b.Source
}

// DerivedView — readonly relation к frozen Store boundary; source файлов у неё нет.
// Фильтр просматривает immutable полные строки выдачи, включая текст за preview.
// Материализация в отдельный cache может копировать строки для независимого Close.
type DerivedView struct {
	// Store — заимствованное read-only поколение, Boundary фиксирует подтверждённый префикс.
	Store    *Store
	Boundary Boundary
	// Pattern — literal UTF-8, Admission допускает KMP prefix перед allocation.
	Pattern   string
	Admission func(context.Context, uint64) (func(), error)
}

// Scan потоково выдаёт возрастающие исходные ordinals и неизменённые ResultRow.
// ctx ограничивает I/O; emit не удерживает borrowed данные. Возвращает число
// выбранных строк/совпадений либо ошибку без изменения исходного Store.
func (v DerivedView) Scan(ctx context.Context, emit func(uint64, ResultRow) error) (uint64, uint64, error) {
	if ctx == nil || v.Store == nil || emit == nil || v.Admission == nil || !utf8.ValidString(v.Pattern) || v.Boundary != v.Store.Boundary() || uint64(len(v.Pattern)) > (math.MaxUint64-(256<<10))/16 {
		return 0, 0, ErrInvalid
	}
	release, err := v.Admission(ctx, uint64(len(v.Pattern))*16+256<<10)
	if err != nil {
		return 0, 0, err
	}
	if release == nil {
		return 0, 0, ErrInvalid
	}
	defer release()
	prefix := make([]int, len(v.Pattern))
	for i, j := 1, 0; i < len(prefix); i++ {
		for j > 0 && v.Pattern[i] != v.Pattern[j] {
			j = prefix[j-1]
		}
		if v.Pattern[i] == v.Pattern[j] {
			j++
		}
		prefix[i] = j
	}
	var selected, matches uint64
	for first := uint64(0); first < v.Boundary.Rows; {
		if err = ctx.Err(); err != nil {
			return selected, matches, err
		}
		rows, e := v.Store.ReadPage(ctx, first, MaxBatchRows)
		if e != nil {
			return selected, matches, e
		}
		if len(rows) == 0 {
			return selected, matches, ErrCorrupt
		}
		for i, row := range rows {
			found := v.Pattern == ""
			j := 0
			e = v.Store.ReadPayload(ctx, row.PayloadRef, 0, row.PayloadRef.Length, func(data []byte) error {
				if found {
					return ctx.Err()
				}
				for _, b := range data {
					for j > 0 && b != v.Pattern[j] {
						j = prefix[j-1]
					}
					if b == v.Pattern[j] {
						j++
					}
					if j == len(v.Pattern) {
						found = true
						break
					}
				}
				return ctx.Err()
			})
			if e != nil {
				return selected, matches, e
			}
			if found {
				if row.MatchRangesRef.Count > math.MaxUint64-matches {
					return selected, matches, ErrInvalid
				}
				if e = emit(first+uint64(i), row); e != nil {
					return selected, matches, e
				}
				selected++
				matches += row.MatchRangesRef.Count
			}
		}
		first += uint64(len(rows))
	}
	if v.Store.Boundary() != v.Boundary {
		return selected, matches, ErrCorrupt
	}
	return selected, matches, nil
}

// CopyDerivedRow материализует одну immutable запись в независимый disk cache.
// ctx ограничивает работу, from/to — различные stores, row — запись from.
// Возвращает запись с новыми payload refs и прежними source/range/version/номером;
// подтверждение CommitBatch остаётся у caller. Никакой исходный файл не читается.
func CopyDerivedRow(ctx context.Context, from, to *Store, row ResultRow) (ResultRow, error) {
	if from == nil || to == nil || from == to {
		return ResultRow{}, ErrInvalid
	}
	text, err := to.AppendPayload(ctx, func(emit func([]byte) error) error {
		return from.ReadPayload(ctx, row.PayloadRef, 0, row.PayloadRef.Length, emit)
	})
	if err != nil {
		return ResultRow{}, err
	}
	w, err := to.StartRanges(ctx)
	if err != nil {
		return ResultRow{}, err
	}
	if err = from.ReadRanges(ctx, row.MatchRangesRef, func(m MatchRange) error { return w.Append(ctx, m) }); err != nil {
		w.Abort()
		return ResultRow{}, err
	}
	ranges, err := w.Finish(ctx)
	if err != nil {
		return ResultRow{}, err
	}
	row.PayloadRef = text
	row.MatchRangesRef = ranges
	return row, nil
}
