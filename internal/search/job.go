package search

import (
	"context"
	"hash"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// CommitPoint описывает полный durable пакет ResultStore, не draft текущей строки.
type CommitPoint struct {
	// Generation/Offset адресуют index boundary, Rows/Matches — общие счётчики набора.
	Generation, Offset, Rows, Matches uint64
}

// JobSink принимает только целые строки той же версии. Все методы выполняются
// последовательно одним owner; файловые реализации используют controlled worker.
type JobSink interface {
	// BeginLine заимствует line до EndLine/AbortLine и не публикует draft.
	BeginLine(ctx context.Context, line PreparedLine) error
	// Match добавляет точный mapped диапазон текущей строки, не RAM массив всех hits.
	Match(ctx context.Context, match MappedMatch) error
	// EndLine завершает строку; true запрашивает flush ограниченной рабочей порции.
	EndLine(ctx context.Context) (bool, error)
	// AbortLine закрывает текущий draft без подтверждения частичных диапазонов.
	AbortLine()
	// Commit синхронизирует все подготовленные полные строки и возвращает durable границу.
	Commit(ctx context.Context) (CommitPoint, error)
	// SaveCheckpoint атомарно сохраняет c только после Commit и Sync каталога.
	SaveCheckpoint(ctx context.Context, c Checkpoint) error
	// Restore проверяет границу/pin и обследует только собственный неподтверждённый
	// хвост после VerifyResume и подтверждённой остановки прежних I/O owners.
	Restore(ctx context.Context, c Checkpoint) error
}

// LineScanner выполняет сопоставление line и синхронно вызывает emit с основными
// UTF-8 ranges относительно строки. ctx задаёт отмену. Regexp реализация сначала
// получает полный результат controlled worker; emit не вызывается при TimeLimit.
type LineScanner func(ctx context.Context, line PreparedLine, emit func(Match) error) error

// JobProgress содержит только численные метрики, без текста/шаблонов/путей.
type JobProgress struct {
	// Bytes/SourceLine — обработанная граница; Rows/Matches — подтверждённый префикс.
	Bytes, SourceLine, Rows, Matches uint64
}

// JobResult отделяет полноту от счётчиков последней сохранённой контрольной точки.
type JobResult struct {
	// Completed устанавливается только после успешного EOF, Verify, Commit и checkpoint.
	Completed bool
	// Checkpoint/Progress сохраняют подтверждённый префикс при ошибке/отмене.
	Checkpoint *Checkpoint
	Progress   JobProgress
}

// Job связывает input, matcher и durable sink без общего срока большого поиска.
// Один Run принадлежит одному coordinator; сам Job не запускает фоновые горутины.
type Job struct {
	// Request/Input/Sink/ScanLine закреплены на всё время запуска.
	Request  SearchRequest
	Input    JobInput
	Sink     JobSink
	ScanLine LineScanner
	// Resume задаёт проверяемую прошлую границу; nil начинает новый источник.
	Resume *Checkpoint
	// Now задаёт управляемые часы, nil выбирает time.Now. Progress вызывается ≤10/с.
	Now      func() time.Time
	Progress func(JobProgress) error
	// ResumeProgress получает done/total при единственной O(prefix) проверке restart.
	ResumeProgress func(done, total uint64) error
}

// Run обрабатывает весь Input без индекса/prepass и без cutoff по общему времени.
// ctx управляет отменой, файловые deadlines и regexpCallBudget исполняют adapters.
// Возвращает подтверждённый JobResult и ошибку; ошибка не подменяется Completed,
// неподтверждённая строка отбрасывается. Checkpoint публикуется после полной строки
// не реже 8 МиБ/1 с полезной работы либо заполнения bounded sink порции.
// Это гранулярность recovery, не предел поиска; отмена проверяется на каждой
// строке/64-КиБ порции независимо от момента следующей фиксации.
func (j Job) Run(ctx context.Context) (report JobResult, failure error) {
	if ctx == nil || j.Request.Validate() != nil || j.Input.Format.Validate() != nil || j.Input.Bytes > math.MaxInt64 || j.Input.Coordinates == nil || j.Input.PrefixReader == nil || j.Input.Verify == nil || j.Input.Scan == nil || j.Input.DecoderAt == nil || j.Sink == nil || j.ScanLine == nil {
		return report, ErrInvalid
	}
	now := j.Now
	if now == nil {
		now = time.Now
	}
	query, err := QueryHash(j.Request, j.Input.Format)
	if err != nil {
		return report, err
	}
	if err = j.Input.Verify(ctx); err != nil {
		return report, err
	}
	var digest hash.Hash
	confirmedRaw := uint64(0)
	if j.Resume != nil {
		digest, err = j.Resume.VerifyResume(ctx, j.Input.PrefixReader, j.Input.Version, query, j.ResumeProgress)
		if err != nil {
			return report, err
		}
		if err = j.Sink.Restore(ctx, *j.Resume); err != nil {
			return report, err
		}
		confirmedRaw = j.Resume.ConfirmedRaw
		copyCheckpoint := *j.Resume
		report.Checkpoint = &copyCheckpoint
		report.Progress.Rows = copyCheckpoint.ConfirmedRows
		report.Progress.Bytes = copyCheckpoint.ConfirmedRaw
		if copyCheckpoint.Lines.Line > 0 {
			report.Progress.SourceLine = copyCheckpoint.Lines.Line - 1
		}
	}
	tracker, err := newPrefixTracker(ctx, digest, confirmedRaw)
	if err != nil {
		return report, err
	}
	lastCommittedAt, lastProgressAt := now(), now()
	var lastLine PreparedLine
	seenLine := false
	commit := func(line PreparedLine) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := j.Input.Verify(ctx); err != nil {
			return err
		}
		prefix, err := tracker.prefix(line.NextRaw)
		if err != nil {
			return err
		}
		decoder, position, err := j.Input.DecoderAt(ctx, line)
		if err != nil {
			return err
		}
		if line.Number == math.MaxUint64 {
			return ErrInvalid
		}
		point, err := j.Sink.Commit(ctx)
		if err != nil {
			return err
		}
		checkpoint := Checkpoint{Schema: 1, QuerySHA256: query, Version: j.Input.Version, Format: j.Input.Format, ConfirmedRaw: line.NextRaw, PrefixSHA256: prefix, StoreGeneration: point.Generation, CommittedStoreOffset: point.Offset, ConfirmedRows: point.Rows, Decoder: decoder, RootPosition: position, Lines: source.NewLineCounter(line.Number+1, line.NextRaw).State()}
		if err = checkpoint.valid(); err != nil {
			return err
		}
		if err = j.Sink.SaveCheckpoint(ctx, checkpoint); err != nil {
			return err
		}
		report.Checkpoint = &checkpoint
		report.Progress.Rows, report.Progress.Matches = point.Rows, point.Matches
		confirmedRaw, lastCommittedAt = line.NextRaw, now()
		return nil
	}
	err = j.Input.Scan(ctx, j.Resume, tracker.observe, func(line PreparedLine) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if line.Number == 0 || line.NextRaw > j.Input.Bytes || line.RawStart > line.RawEnd || line.RawEnd > line.NextRaw || line.NextRaw < confirmedRaw {
			return ErrInvalid
		}
		lastLine, seenLine = line, true
		mapper, err := NewLineMapper(line, j.Input.Coordinates, j.Input.Version.Revision)
		if err != nil {
			return err
		}
		if err = j.Sink.BeginLine(ctx, line); err != nil {
			return err
		}
		complete := false
		defer func() {
			if !complete {
				j.Sink.AbortLine()
			}
		}()
		err = j.ScanLine(ctx, line, func(hit Match) error {
			mapped, err := mapper.Map(ctx, hit)
			if err != nil {
				return err
			}
			return j.Sink.Match(ctx, mapped)
		})
		if err != nil {
			return err
		}
		flush, err := j.Sink.EndLine(ctx)
		if err != nil {
			return err
		}
		complete = true
		report.Progress.Bytes, report.Progress.SourceLine = line.NextRaw, line.Number
		if flush || line.NextRaw-confirmedRaw >= 8<<20 || now().Sub(lastCommittedAt) >= time.Second {
			if err = commit(line); err != nil {
				return err
			}
		}
		if j.Progress != nil && now().Sub(lastProgressAt) >= 100*time.Millisecond {
			if err = j.Progress(report.Progress); err != nil {
				return err
			}
			lastProgressAt = now()
		}
		return nil
	})
	if err != nil {
		return report, err
	}
	if err = ctx.Err(); err != nil {
		return report, err
	}
	if tracker.count != j.Input.Bytes {
		return report, source.ErrStaleSource
	}
	if seenLine {
		if err = commit(lastLine); err != nil {
			return report, err
		}
	} else if j.Resume == nil || j.Resume.ConfirmedRaw != j.Input.Bytes {
		return report, ErrInvalid
	} else if err = j.Input.Verify(ctx); err != nil {
		return report, err
	} else {
		point, err := j.Sink.Commit(ctx)
		if err != nil {
			return report, err
		}
		if point.Generation != j.Resume.StoreGeneration || point.Offset != j.Resume.CommittedStoreOffset || point.Rows != j.Resume.ConfirmedRows {
			return report, ErrCheckpointCorrupt
		}
		report.Progress.Rows, report.Progress.Matches = point.Rows, point.Matches
	}
	report.Completed = true
	return report, nil
}
