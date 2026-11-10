package app

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// SearchScopeReport отделяет durable состояние от терминального исхода запуска.
type SearchScopeReport struct {
	// State содержит последний совместно закреплённый префикс, в том числе при отказе.
	State SearchRunState
	// Completeness и Actuality не выводятся друг из друга.
	Completeness result.Completeness
	Actuality    result.Actuality
}

// SearchScopeRunner выполняет всю область последовательно без готового индекса
// и общего deadline. Владельцем Run является один background coordinator, не Qt.
type SearchScopeRunner struct {
	// Request фиксируется Snapshot перед обходом; Store/Ledger/Journal — writable
	// файлы одного identity, уже допущенные governor и закреплённые именами на диске.
	Request search.SearchRequest
	Store   *result.Store
	Ledger  *result.Ledger
	Journal *SearchRunJournal
	// Walker нужен только каталогу; при resume восстановлен на Directory cursor.
	Walker *worker.DirectoryWalker
	// Scanner заранее проверяет синтаксис; Open читает один target через worker,
	// возвращая capabilities, которые runner закрывает даже при ошибке открытия.
	// Resolve восстанавливает immutable путь SourceRoot до ledger/resume; I/O нет.
	Resolve func(search.SearchTarget) (search.SearchTarget, error)
	Scanner *SearchScanner
	Open    func(ctx context.Context, target search.SearchTarget, sourceID uint64) (*SearchInput, error)
	// Resume задаётся только после настоящего сбоя, Wait/обследования, Resume store/
	// ledger и OpenPathQueue на соответствующих границах. Живой пакет не перезапускается.
	Resume *SearchRunState
	// Progress получает численный source progress без текста/путей; Published —
	// только durable manifest. Callback выполняется синхронно, UI ставит его в очередь.
	Progress  func(sourceID uint64, progress search.JobProgress) error
	Published func(SearchRunState) error
	// Now задаёт часы порционных checkpoint для управляемых сценариев; nil — time.Now.
	Now func() time.Time
	// GroupCommits объединяет durability bounded metadata пакетов до следующей
	// 8 МиБ/1 с checkpoint Job. Набор остаётся дисковым, RAM не растёт с rows.
	GroupCommits bool
	// state/started принадлежат одному Run и запрещают повтор аварийного owner.
	state   SearchRunState
	started bool
}

// searchScopeFileCheckpoint публикует file checkpoint вместе с cursor области.
type searchScopeFileCheckpoint struct {
	runner  *SearchScopeRunner
	ordinal uint64
}

// Save получает уже durable c и закрепляет ledger/позицию каталога одним USR1.
func (s searchScopeFileCheckpoint) Save(ctx context.Context, c search.Checkpoint) error {
	state := SearchRunState{Schema: 1, Identity: s.runner.Store.Identity(), Boundary: s.runner.Store.Boundary(), Ledger: s.runner.Ledger.Boundary(), Ordinal: s.ordinal, File: &c}
	if s.runner.Request.Scope == search.DirectoryScope {
		cursor, err := s.runner.Walker.Checkpoint(ctx)
		if err != nil {
			return err
		}
		state.Directory = &cursor
	}
	return s.runner.publish(ctx, state)
}

// Restore сверяет c с фактически сохранённой manifest после проверки file prefix.
func (s searchScopeFileCheckpoint) Restore(ctx context.Context, c search.Checkpoint) error {
	state, err := s.runner.Journal.Load(ctx)
	if err != nil {
		return err
	}
	if state.File == nil || state.Ordinal != s.ordinal || state.Boundary != s.runner.Store.Boundary() || state.Ledger != s.runner.Ledger.Boundary() {
		return search.ErrCheckpointCorrupt
	}
	a, err := search.EncodeCheckpoint(*state.File)
	if err != nil {
		return err
	}
	b, err := search.EncodeCheckpoint(c)
	if err != nil || string(a) != string(b) {
		return search.ErrCheckpointCorrupt
	}
	return nil
}

// publish не меняет видимую границу при отказе journal Write/Sync.
func (r *SearchScopeRunner) publish(ctx context.Context, state SearchRunState) error {
	if err := r.Journal.Save(ctx, state); err != nil {
		return err
	}
	r.state = state
	if r.Published != nil {
		return r.Published(state)
	}
	return nil
}

// sameScopeVersion сопоставляет фиксированные root/revision или дисковую версию.
func sameScopeVersion(a, b search.SearchVersion) bool {
	if a.DocumentID != b.DocumentID || a.RootID != b.RootID || a.Revision != b.Revision || (a.Source == nil) != (b.Source == nil) {
		return false
	}
	return a.Source == nil || a.Source.ObservedEqual(*b.Source)
}

// Run обходит всю Request и закрывает каждый SearchInput перед следующим.
// ctx задаёт отмену, а отдельные I/O/regexp deadlines остаются у worker. Возвращает
// последний durable префикс и ошибку без ложного Completed. Новый search ID нужен
// для нового запуска; resume использует сохранённую identity и проверенный prefix.
func (r *SearchScopeRunner) Run(ctx context.Context) (report SearchScopeReport, failure error) {
	report.Completeness, report.Actuality = result.Incomplete, result.Current
	if r == nil || ctx == nil || r.started || r.Store == nil || r.Ledger == nil || r.Journal == nil || r.Scanner == nil || r.Open == nil || r.Request.Scope == search.DirectoryScope && r.Walker == nil {
		return report, search.ErrInvalid
	}
	r.started = true
	failure = Guard(r.Request.ID, Search, func() error {
		request, err := r.Request.Snapshot()
		if err != nil {
			return err
		}
		r.Request = request
		query, err := search.QueryHash(request, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
		if err != nil {
			return err
		}
		if request.ID != r.Store.Identity().SetID || query != r.Store.Identity().QuerySHA256 {
			return search.ErrCheckpointCorrupt
		}
		if r.Resume != nil {
			if err = r.Resume.validate(); err != nil {
				return err
			}
			if r.Resume.Completed || r.Resume.Identity != r.Store.Identity() || r.Resume.Boundary != r.Store.Boundary() || r.Resume.Ledger != r.Ledger.Boundary() {
				return search.ErrCheckpointCorrupt
			}
			durable, err := r.Journal.Load(ctx)
			if err != nil {
				return err
			}
			a, _ := json.Marshal(durable)
			b, _ := json.Marshal(r.Resume)
			if string(a) != string(b) {
				return search.ErrCheckpointCorrupt
			}
			r.state = durable
			if request.Scope == search.DirectoryScope {
				if durable.Directory == nil && durable.File != nil || durable.Directory != nil && (r.Walker.Resume == nil || *r.Walker.Resume != *durable.Directory) {
					return search.ErrCheckpointCorrupt
				}
			} else if durable.Directory != nil {
				return search.ErrCheckpointCorrupt
			}
		} else {
			if _, err = r.Journal.Load(ctx); !errors.Is(err, ErrSearchCheckpointAbsent) {
				if err != nil {
					return err
				}
				return search.ErrCheckpointCorrupt
			}
			if r.Store.Boundary().Rows != 0 || r.Ledger.Boundary().Sources != 0 || r.Ledger.Boundary().Skips != 0 {
				return search.ErrCheckpointCorrupt
			}
			if err = r.publish(ctx, SearchRunState{Schema: 1, Identity: r.Store.Identity(), Boundary: r.Store.Boundary(), Ledger: r.Ledger.Boundary()}); err != nil {
				return err
			}
		}
		pending := r.Resume != nil && (r.Resume.File != nil || r.Resume.FileSkipped)
		opened := uint64(0)
		err = search.PlanArea(ctx, request, r.Walker, func(target search.SearchTarget) (failure error) {
			if r.Resolve != nil {
				var err error
				target, err = r.Resolve(target)
				if err != nil {
					return err
				}
			}

			if opened == math.MaxUint64 {
				return search.ErrResource
			}
			opened++
			if request.Scope != search.DirectoryScope && r.Resume != nil && opened < r.Resume.Ordinal {
				return nil
			}
			ordinal := r.Ledger.Boundary().Sources + 1
			var resume *search.Checkpoint
			if pending {
				ordinal, resume = r.Resume.Ordinal, r.Resume.File
				pending = false
				if r.Resume.FileSkipped {
					record, err := r.Ledger.ReadSource(ctx, ordinal)
					if err != nil {
						return err
					}
					if record.Target.Path != target.Path {
						return search.ErrStaleArea
					}
					return nil
				}
			}
			input, openErr := r.Open(ctx, target, ordinal)
			// Не используем отменённый ctx для обязательного закрытия capability.
			cleanup := func() error {
				if input == nil {
					return nil
				}
				closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				return input.Close(closeCtx)
			}
			defer func() { failure = errors.Join(failure, cleanup()) }()
			if openErr != nil {
				if resume == nil && request.Scope == search.DirectoryScope && ordinarySearchOpenError(openErr) {
					return r.Ledger.Append(ctx, result.LedgerEntry{Skipped: &search.SkippedFile{Path: target.Path, Reason: "ReadFailed"}})
				}
				return openErr
			}
			if input == nil {
				return search.ErrInvalid
			}
			if request.DirectoryFormat != nil && input.Input.Format != *request.DirectoryFormat {
				return search.ErrInvalid
			}
			if resume != nil {
				record, err := r.Ledger.ReadSource(ctx, ordinal)
				if err != nil {
					return err
				}
				if record.Target.Path != target.Path || record.Format != input.Input.Format || !sameScopeVersion(record.Target.Version, input.Input.Version) || !sameScopeVersion(resume.Version, input.Input.Version) {
					return source.ErrStaleSource
				}
			} else {
				if ordinal == 0 {
					return search.ErrResource
				}
				if err := r.Ledger.Append(ctx, result.LedgerEntry{Source: &result.SourceRecord{ID: ordinal, Target: search.SearchTarget{Path: target.Path, Version: input.Input.Version}, Format: input.Input.Format, DisplayName: input.DisplayName}}); err != nil {
					return err
				}
			}
			sink, err := NewSearchResultSink(r.Store, ordinal, input.Input.Version, input.Input.Coordinates, searchScopeFileCheckpoint{r, ordinal})
			if err != nil {
				return err
			}
			sink.group = r.GroupCommits
			job := search.Job{Request: request, Input: input.Input, Sink: sink, ScanLine: r.Scanner.ScanLine, Resume: resume, Now: r.Now}
			if r.Progress != nil {
				job.Progress = func(p search.JobProgress) error { return r.Progress(ordinal, p) }
			}
			outcome, err := job.Run(ctx)
			if err != nil && ctx.Err() == nil && request.Scope == search.DirectoryScope && !errors.Is(err, source.ErrStaleSource) && ordinarySearchOpenError(err) {
				// Decoder отверг текущую неполную строку; все worker I/O завершились.
				// Сохраняем прежний durable префикс и отбрасываем только draft bytes.
				if discardErr := r.Store.DiscardDraft(ctx, r.state.Boundary); discardErr != nil {
					return errors.Join(err, discardErr)
				}
				reason := "ReadFailed"
				if errors.Is(err, source.ErrInvalidEncoding) || errors.Is(err, source.ErrBOM) {
					reason = "InvalidEncoding"
				}
				if skipErr := r.Ledger.Append(ctx, result.LedgerEntry{Skipped: &search.SkippedFile{Path: target.Path, Reason: reason}}); skipErr != nil {
					return errors.Join(err, skipErr)
				}
				cursor, cursorErr := r.Walker.Checkpoint(ctx)
				if cursorErr != nil {
					return errors.Join(err, cursorErr)
				}
				return r.publish(ctx, SearchRunState{Schema: 1, Identity: r.Store.Identity(), Boundary: r.Store.Boundary(), Ledger: r.Ledger.Boundary(), Ordinal: ordinal, FileSkipped: true, Directory: &cursor})
			}
			if err != nil {
				return err
			}
			if !outcome.Completed {
				return search.ErrCheckpointCorrupt
			}
			return nil
		}, func(skip search.SkippedFile) error { return r.Ledger.Append(ctx, result.LedgerEntry{Skipped: &skip}) })
		if err != nil {
			return err
		}
		if pending {
			return search.ErrStaleArea
		}
		state := r.state
		state.Ledger, state.Completed = r.Ledger.Boundary(), true
		return r.publish(ctx, state)
	})
	report.State = r.state
	if failure == nil && r.state.Completed && r.state.Ledger.Skips == 0 {
		report.Completeness = result.Completed
	} else if errors.Is(failure, context.Canceled) {
		report.Completeness = result.Cancelled
	}
	if errors.Is(failure, source.ErrStaleSource) || errors.Is(failure, search.ErrStaleArea) {
		report.Actuality = result.Stale
	}
	return report, failure
}

// ordinarySearchOpenError различает явный пропуск отдельного файла и отказ
// deadline/worker/resource, после которого нельзя продолжать I/O в том же owner.
func ordinarySearchOpenError(err error) bool {
	if errors.Is(err, source.ErrInvalidEncoding) || errors.Is(err, source.ErrBOM) {
		return true
	}
	var remote *worker.RemoteError
	if !errors.As(err, &remote) {
		return false
	}
	switch remote.Code {
	case "AccessDenied", "NotFound", "UnsafeSource", "InvalidEncoding", "IOFailure":
		return true
	}
	return false
}
