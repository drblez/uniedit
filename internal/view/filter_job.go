package view

import (
	"context"
	"crypto/sha256"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"hash"
	"math"
	"time"
)

// FilterProgress содержит только исходные bytes/строки и число опорных строк.
type FilterProgress struct {
	// Bytes/Lines/CoreVisible — полный обработанный prefix, не экранные индексы.
	Bytes, Lines, CoreVisible uint64
	// TotalBytes известен из snapshot; ContextPage/Pages относятся ко второй фазе.
	TotalBytes, ContextPage, Pages uint64
}

// FilterJob строит опорное пересечение по полному immutable input, не native окну.
// Контекст/исключения отдельно применяет ApplyFilterVisibility после EOF.
type FilterJob struct {
	// Chain/Input/Core закрепляют одну исходную версию и новый draft generation.
	Chain FilterChain
	Input search.JobInput
	Core  *VisibilityWriter
	// ScopeSHA дополнительно закрепляет frozen visibility/exclusion input;
	// нулевой hash обычного ONLY не добавляет другой области чтения.
	ScopeSHA [32]byte
	// Match синхронно проверяет predicate на полной PreparedLine, включая scratch.
	Match func(context.Context, search.PreparedLine, LinePredicate) (bool, error)
	// Save публикует bounded checkpoint после Sync core; не меняет active view.
	Save func(context.Context, FilterCheckpoint) error
	// Space проверяет реальный доступный объём до следующей записи, без общей квоты файла.
	Space func(context.Context, uint64) error
	// Progress/Now задают численный прогресс и управляемые часы, nil — без progress/реальные.
	Progress func(FilterProgress) error
	Now      func() time.Time
}

// FilterJobResult отделяет полный Core от последней устойчивой контрольной точки.
type FilterJobResult struct {
	// Core ненулевой только после полного EOF, Verify и Commit.
	Core *VisibilityStore
	// Checkpoint сохраняется и при Cancel/ошибке; bitmap draft не становится Ready.
	Checkpoint *FilterCheckpoint
	// Progress — фактически обработанные численные данные.
	Progress FilterProgress
}

// Run потоково обрабатывает весь input без cutoff размера/числа строк/времени.
// ctx отменяет работу, resume разрешён только exact Sync границе той же Chain и
// SourceVersion; после restart проверяется весь подтверждённый raw prefix.
// Возвращает полный store либо checkpoint/ошибку. Повтор не публикует второй view
// и не меняет document/dirty/history. Caller владеет физическими fd/Close/Wait.
func (j FilterJob) Run(ctx context.Context, resume *FilterCheckpoint) (report FilterJobResult, failure error) {
	if ctx == nil || j.Chain.Validate() != nil || j.Core == nil || j.Match == nil || j.Save == nil || j.Space == nil || j.Input.Verify == nil || j.Input.Scan == nil || j.Input.DecoderAt == nil || j.Input.PrefixReader == nil || j.Input.Version.RootID != j.Chain.RootID || j.Input.Version.Revision != j.Chain.Revision || j.Core.header.identity.FilterID != j.Chain.ID || j.Core.header.identity.RootID != j.Chain.RootID || j.Core.header.identity.Revision != j.Chain.Revision || j.Core.failed || j.Core.finished {
		return report, ErrFilterInvalid
	}
	fingerprint, err := j.Chain.Fingerprint()
	if err != nil {
		return report, err
	}
	if j.ScopeSHA != ([32]byte{}) {
		var joined [64]byte
		copy(joined[:32], fingerprint[:])
		copy(joined[32:], j.ScopeSHA[:])
		fingerprint = sha256.Sum256(joined[:])
	}
	if err = j.Input.Verify(ctx); err != nil {
		return report, err
	}
	now := j.Now
	if now == nil {
		now = time.Now
	}
	working := make([]byte, VisibilityPageLines/8)
	var count uint32
	var matched, rows, nextUTF8 uint64
	var lastEOL document.EOL
	var digest hash.Hash
	var sourceResume *search.Checkpoint
	if resume != nil {
		if err = resume.validate(); err != nil {
			return report, err
		}
		if resume.ChainSHA != fingerprint || resume.Core.Identity != j.Core.header.identity || resume.Core.Lines != j.Core.lines || resume.Core.Pages != j.Core.written || resume.Core.Visible != j.Core.visible || resume.Core.DataEnd != j.Core.header.dataEnd || resume.Core.DirectoryEnd != j.Core.header.directoryEnd {
			return report, ErrFilterStale
		}
		digest, err = resume.Source.VerifyResume(ctx, j.Input.PrefixReader, j.Input.Version, fingerprint, nil)
		if err != nil {
			return report, err
		}
		copy(working, resume.WorkingBits)
		count, matched = resume.WorkingCount, resume.WorkingVisible
		rows = resume.Source.ConfirmedRows
		lastEOL = resume.LastEOL
		nextUTF8 = resume.NextUTF8
		sourceResume = &resume.Source
		copyCheckpoint := *resume
		copyCheckpoint.WorkingBits = append([]byte(nil), resume.WorkingBits...)
		report.Checkpoint = &copyCheckpoint
	} else if j.Core.written != 0 || j.Core.lines != 0 {
		return report, ErrFilterInvalid
	}
	confirmed := uint64(0)
	if resume != nil {
		confirmed = resume.Source.ConfirmedRaw
	}
	tracker, err := search.NewRawPrefixTracker(ctx, digest, confirmed)
	if err != nil {
		return report, err
	}
	report.Progress = FilterProgress{Bytes: confirmed, Lines: rows, CoreVisible: j.Core.visible + matched, TotalBytes: j.Input.Bytes}
	lastCommit, lastProgress := now(), now()
	appendPage := func() error {
		if count == 0 {
			return nil
		}
		page := VisibilityPage{Generation: j.Core.header.identity.Generation, FirstSourceLine: j.Core.lines + 1, Count: count, Kind: VisibilityBitmap, VisibleCount: matched, PrefixVisibleCount: j.Core.visible, Bits: working[:(uint64(count)+7)/8]}
		if matched == 0 {
			page.Kind = VisibilityNone
			page.Bits = nil
		} else if matched == uint64(count) {
			page.Kind = VisibilityAll
			page.Bits = nil
		}
		if err := j.Space(ctx, uint64(len(page.Bits))+visibilityEntryBytes); err != nil {
			return err
		}
		if err := j.Core.Append(ctx, page); err != nil {
			return err
		}
		clear(working)
		count, matched = 0, 0
		return nil
	}
	commit := func(line search.PreparedLine) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := j.Input.Verify(ctx); err != nil {
			return err
		}
		prefix, err := tracker.Prefix(line.NextRaw)
		if err != nil {
			return err
		}
		decoder, position, err := j.Input.DecoderAt(ctx, line)
		if err != nil {
			return err
		}
		boundary, err := j.Core.SyncDraft(ctx)
		if err != nil {
			return err
		}
		cp := FilterCheckpoint{Schema: 1, ChainSHA: fingerprint, Core: boundary, WorkingCount: count, WorkingVisible: matched, WorkingBits: append([]byte(nil), working[:(uint64(count)+7)/8]...), LastEOL: lastEOL, NextUTF8: nextUTF8, Source: search.Checkpoint{Schema: 1, QuerySHA256: fingerprint, Version: j.Input.Version, Format: j.Input.Format, ConfirmedRaw: line.NextRaw, PrefixSHA256: prefix, StoreGeneration: boundary.Identity.Generation, CommittedStoreOffset: boundary.DirectoryEnd, ConfirmedRows: rows, Decoder: decoder, RootPosition: position, Lines: source.NewLineCounter(rows+1, line.NextRaw).State()}}
		if err = cp.validate(); err != nil {
			return err
		}
		if err = j.Space(ctx, 16<<10); err != nil {
			return err
		}
		if err = j.Save(ctx, cp); err != nil {
			return err
		}
		report.Checkpoint = &cp
		confirmed = line.NextRaw
		lastCommit = now()
		return nil
	}
	var lastLine search.PreparedLine
	seen := false
	consume := func(line search.PreparedLine) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if rows >= math.MaxUint64-1 || line.Number != rows+1 || line.NextRaw > j.Input.Bytes || line.RawStart > line.RawEnd || line.RawEnd > line.NextRaw {
			return ErrFilterInvalid
		}
		yes := true
		for _, predicate := range j.Chain.Predicates {
			ok, err := j.Match(ctx, line, predicate)
			if err != nil {
				return err
			}
			if !ok {
				yes = false
				break
			}
		}
		if yes {
			working[count/8] |= 1 << (count % 8)
			matched++
		}
		count++
		rows++
		lastLine = line
		seen = true
		lastEOL = line.EOL
		utf8End, err := document.Add64(line.UTF8Start, line.Bytes)
		if err != nil {
			return err
		}
		endingBytes := uint64(0)
		if line.EOL == document.CRLF {
			endingBytes = 2
		} else if line.EOL == document.CR || line.EOL == document.LF {
			endingBytes = 1
		}
		nextUTF8, err = document.Add64(utf8End, endingBytes)
		if err != nil {
			return err
		}
		report.Progress.Bytes, report.Progress.Lines = line.NextRaw, rows
		report.Progress.CoreVisible = j.Core.visible + matched
		full := uint64(count) == VisibilityPageLines
		if full {
			if err = appendPage(); err != nil {
				return err
			}
		}
		if full || line.NextRaw-confirmed >= 8<<20 || now().Sub(lastCommit) >= time.Second {
			if err = commit(line); err != nil {
				return err
			}
		}
		if j.Progress != nil && now().Sub(lastProgress) >= 100*time.Millisecond {
			if err = j.Progress(report.Progress); err != nil {
				return err
			}
			lastProgress = now()
		}
		return nil
	}
	if resume == nil || resume.Source.ConfirmedRaw != j.Input.Bytes {
		if err = j.Input.Scan(ctx, sourceResume, tracker.Observe, consume); err != nil {
			return report, err
		}
	}
	if err = ctx.Err(); err != nil {
		return report, err
	}
	if tracker.Bytes() != j.Input.Bytes {
		return report, source.ErrStaleSource
	}
	// Общий search scanner не выпускает искусственную пустую строку после EOL.
	// Для представления документа она реальна (как в Scintilla/GoToLine), поэтому
	// context может раскрыть её; номер сохраняется в checkpoint ровно один раз.
	if rows > 0 && lastEOL != "" {
		empty := search.PreparedLine{Number: rows + 1, RawStart: j.Input.Bytes, RawEnd: j.Input.Bytes, NextRaw: j.Input.Bytes, UTF8Start: nextUTF8}
		if err = consume(empty); err != nil {
			return report, err
		}
	}
	if seen {
		if err = commit(lastLine); err != nil {
			return report, err
		}
	}
	if err = j.Input.Verify(ctx); err != nil {
		return report, err
	}
	if err = appendPage(); err != nil {
		return report, err
	}
	core, err := j.Core.Commit(ctx)
	if err != nil {
		return report, err
	}
	report.Core = core
	return report, nil
}

// ApplyFilterVisibility расширяет полное core множество контекстом, затем
// исключает manual строки. ctx/chain/core/excluded/output заимствуются; space
// проверяет записи, progress сообщает страницы. Возвращает только полный store
// той же версии либо ошибку; ни N, ни число строк не ограничены RAM буфером.
func ApplyFilterVisibility(ctx context.Context, chain FilterChain, core, excluded *VisibilityStore, output *VisibilityWriter, space func(context.Context, uint64) error, progress func(FilterProgress) error) (*VisibilityStore, error) {
	if ctx == nil || chain.Validate() != nil || core == nil || output == nil || space == nil || core.header.identity.FilterID != chain.ID || core.header.identity.RootID != chain.RootID || core.header.identity.Revision != chain.Revision || output.header.identity.RootID != chain.RootID || output.header.identity.Revision != chain.Revision || output.header.identity.FilterID != chain.ID || output.header.identity.Generation == core.header.identity.Generation {
		return nil, ErrFilterInvalid
	}
	if excluded != nil && (excluded.header.identity != chain.ManualExcluded || excluded.header.lines != core.header.lines) {
		return nil, ErrFilterStale
	}
	if excluded == nil && chain.ManualExcluded != (VisibilityIdentity{}) {
		return nil, ErrFilterStale
	}
	prefix := uint64(0)
	for index := uint64(0); index < core.header.pages; index++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, err := core.Page(ctx, index)
		if err != nil {
			return nil, err
		}
		visible := make([]byte, (uint64(page.Count)+7)/8)
		if chain.ContextN == 0 {
			if page.Kind == VisibilityBitmap {
				copy(visible, page.Bits)
			} else if page.Kind == VisibilityAll {
				for i := uint64(0); i < uint64(page.Count); i++ {
					visible[i/8] |= 1 << (i % 8)
				}
			}
		} else {
			left, right := uint64(0), uint64(0)
			if page.PrefixVisibleCount > 0 {
				left, err = core.Select(ctx, page.PrefixVisibleCount)
				if err != nil {
					return nil, err
				}
			}
			after := page.PrefixVisibleCount + page.VisibleCount
			if after < core.header.visible {
				right, err = core.Select(ctx, after+1)
				if err != nil {
					return nil, err
				}
			}
			set := func(i uint64) bool {
				if page.Kind == VisibilityAll {
					return true
				}
				return page.Kind == VisibilityBitmap && page.Bits[i/8]&(1<<(i%8)) != 0
			}
			for i := uint64(0); i < uint64(page.Count); i++ {
				line := page.FirstSourceLine + i
				if set(i) {
					left = line
				}
				if left > 0 && line-left <= chain.ContextN {
					visible[i/8] |= 1 << (i % 8)
				}
			}
			for i := uint64(page.Count); i > 0; {
				i--
				line := page.FirstSourceLine + i
				if set(i) {
					right = line
				}
				if right > 0 && right-line <= chain.ContextN {
					visible[i/8] |= 1 << (i % 8)
				}
			}
		}
		if excluded != nil {
			removed, err := excluded.Page(ctx, index)
			if err != nil {
				return nil, err
			}
			if removed.Kind == VisibilityAll {
				clear(visible)
			} else if removed.Kind == VisibilityBitmap {
				for i := range visible {
					visible[i] &= ^removed.Bits[i]
				}
			}
		}
		page.Generation = output.header.identity.Generation
		page.PrefixVisibleCount = prefix
		page.Kind = VisibilityBitmap
		page.Bits = visible
		count, err := pageVisible(page)
		if err != nil {
			return nil, err
		}
		page.VisibleCount = count
		if count == 0 {
			page.Kind = VisibilityNone
			page.Bits = nil
		} else if count == uint64(page.Count) {
			page.Kind = VisibilityAll
			page.Bits = nil
		}
		if err = space(ctx, uint64(len(page.Bits))+visibilityEntryBytes); err != nil {
			return nil, err
		}
		if err = output.Append(ctx, page); err != nil {
			return nil, err
		}
		prefix += count
		if progress != nil {
			if err = progress(FilterProgress{Lines: page.FirstSourceLine + (uint64(page.Count) - 1), CoreVisible: prefix, ContextPage: index + 1, Pages: core.header.pages}); err != nil {
				return nil, err
			}
		}
	}
	return output.Commit(ctx)
}

// IsFilterPause позволяет coordinator отличить безопасную уступку от ошибки.
// err — результат callback/checkpoint; возвращает true только для явной паузы.
func IsFilterPause(err error) bool { return errors.Is(err, ErrFilterPaused) }

// ErrFilterPaused требует продолжения от последней Sync границы той же версии.
var ErrFilterPaused = errors.New("фильтрация уступила приоритетной операции")
