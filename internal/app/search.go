package app

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// SearchCheckpointStorage закрепляет search checkpoint независимо от Qt.
// Save получает ctx/c после полного durable batch; Restore проверяет тот же
// сохранённый c после prefix validation и подтверждения старого I/O owner.
type SearchCheckpointStorage interface {
	Save(ctx context.Context, c search.Checkpoint) error
	Restore(ctx context.Context, c search.Checkpoint) error
}

// SearchResultSink связывает push matcher с bounded append-only ResultStore.
// Один sink принадлежит одному source snapshot/coordinator, без фоновых горутин.
type SearchResultSink struct {
	// store/source/version/coordinates неизменяемы в течение одного источника.
	store       *result.Store
	source      uint64
	version     search.SearchVersion
	coordinates search.Coordinates
	checkpoint  SearchCheckpointStorage
	// rows — одна рабочая metadata порция; текста или всех matches в ней нет.
	rows []result.ResultRow
	// line/payload/ranges удерживаются только до EndLine/AbortLine.
	line    search.PreparedLine
	payload result.PayloadRef
	ranges  *result.RangesWriter
	// inLine/failed запрещают reentry и запись после неподтверждённой ошибки.
	inLine, failed bool
	// group допускает StageBatch между общими durable checkpoints Job.
	group bool
}

// NewSearchResultSink создаёт ограниченный writer без файлового I/O. store —
// закреплённое writable поколение, sourceID ненулевой, version/coordinates относятся
// к одному снимку. checkpoint выполняет controlled durability. Возвращает sink
// либо ошибку контракта; backend и RootSnapshot остаются у вызывающего.
func NewSearchResultSink(store *result.Store, sourceID uint64, version search.SearchVersion, coordinates search.Coordinates, checkpoint SearchCheckpointStorage) (*SearchResultSink, error) {
	if store == nil || sourceID == 0 || version.RootID == 0 || version.Revision == 0 || coordinates == nil || checkpoint == nil {
		return nil, ErrInvalid
	}
	if version.Source != nil {
		copySource := *version.Source
		version.Source = &copySource
		if copySource.Validate() != nil {
			return nil, ErrInvalid
		}
	} else if version.DocumentID == 0 {
		return nil, ErrInvalid
	}
	// Числовая schema ResultRow содержит только bounded поля; 128 записей
	// оставляют запас к ABI/metadata порции 256 КиБ без RAM массива всего набора.
	return &SearchResultSink{store: store, source: sourceID, version: version, coordinates: coordinates, checkpoint: checkpoint, rows: make([]result.ResultRow, 0, 128)}, nil
}

// BeginLine заимствует line до EndLine/AbortLine. ctx задаёт отмену; возвращает
// ошибку состояния/контекста. Строка без совпадений не пишет payload на диск.
func (s *SearchResultSink) BeginLine(ctx context.Context, line search.PreparedLine) error {
	if s == nil || ctx == nil || s.inLine || s.failed || line.Number == 0 || len(s.rows) == cap(s.rows) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.line, s.inLine = line, true
	s.payload, s.ranges = result.PayloadRef{}, nil
	return nil
}

// Match добавляет mapped диапазон текущей строки. ctx ограничивает копирование
// payload и I/O; полный текст сохраняется только при первом hit. Возвращает ошибку
// версии/границ/ресурса/хранилища; текущая строка до EndLine остаётся draft.
func (s *SearchResultSink) Match(ctx context.Context, m search.MappedMatch) error {
	if s == nil || ctx == nil || !s.inLine || s.failed || m.Revision != s.version.Revision || m.Range.Validate() != nil || m.Range.Start.RootID != s.version.RootID || m.RawStart < s.line.RawStart || m.RawEnd < m.RawStart || m.RawEnd > s.line.RawEnd || m.UTF8Start < s.line.UTF8Start || m.UTF8End < m.UTF8Start || m.UTF8End-s.line.UTF8Start > s.line.Bytes {
		return ErrInvalid
	}
	if s.ranges == nil {
		var payload result.PayloadRef
		var err error
		if data, resident := s.line.ResidentBytes(); resident {
			payload, err = s.store.AppendBytes(ctx, data)
		} else {
			payload, err = s.store.AppendPayload(ctx, func(emit func([]byte) error) error { return s.line.Stream(ctx, emit) })
		}
		if err != nil {
			return err
		}
		ranges, err := s.store.StartRanges(ctx)
		if err != nil {
			return err
		}
		s.payload, s.ranges = payload, ranges
	}
	return s.ranges.Append(ctx, result.MatchRange{Revision: m.Revision, Range: m.Range, RawStart: document.Count{Known: true, Value: m.RawStart}, RawEnd: document.Count{Known: true, Value: m.RawEnd}, UTF8Start: document.Count{Known: true, Value: m.UTF8Start}, UTF8End: document.Count{Known: true, Value: m.UTF8End}, RunePosition: document.Count{Known: true, Value: m.RuneColumn}})
}

// EndLine завершает диапазоны/metadata только полной строки. ctx задаёт отмену;
// возвращает flush=true при заполнении порции, либо ошибку I/O/координат. До Commit
// подготовленная строка не добавляется в подтверждённые UI счётчики.
func (s *SearchResultSink) EndLine(ctx context.Context) (bool, error) {
	if s == nil || ctx == nil || !s.inLine || s.failed {
		return false, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.ranges != nil {
		ranges, err := s.ranges.Finish(ctx)
		if err != nil {
			return false, err
		}
		start, err := s.coordinates.Position(ctx, s.line.RawStart)
		if err != nil {
			return false, err
		}
		end, err := s.coordinates.Position(ctx, s.line.RawEnd)
		if err != nil {
			return false, err
		}
		s.rows = append(s.rows, result.ResultRow{SourceID: s.source, SourceLine: s.line.Number, Version: s.version, Range: document.DocRange{Start: start, End: end}, PayloadRef: s.payload, MatchRangesRef: ranges})
	}
	s.line, s.ranges, s.inLine = search.PreparedLine{}, nil, false
	if s.group && len(s.rows) == cap(s.rows) {
		full, err := s.store.StageBatch(ctx, s.rows)
		if err != nil {
			s.failed = true
			return false, err
		}
		s.rows = s.rows[:0]
		return full, nil
	}
	return len(s.rows) == cap(s.rows), nil
}

// AbortLine закрывает текущий draft без I/O/удаления и запрещает повтор owner.
// Ранее подтверждённый prefix store/checkpoint остаётся доступным.
func (s *SearchResultSink) AbortLine() {
	if s == nil {
		return
	}
	if s.ranges != nil {
		s.ranges.Abort()
	}
	s.line, s.ranges, s.inLine, s.failed = search.PreparedLine{}, nil, false, true
}

// Commit закрепляет полную bounded порцию rows в пределах ctx и возвращает
// реальный durable CommitPoint. Ошибка блокирует writer; пустой пакет не создаёт
// фиктивный ResultRow или ложное продвижение index.
func (s *SearchResultSink) Commit(ctx context.Context) (search.CommitPoint, error) {
	if s == nil || ctx == nil || s.inLine || s.failed {
		return search.CommitPoint{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return search.CommitPoint{}, err
	}
	if len(s.rows) > 0 {
		var err error
		if s.group {
			_, err = s.store.StageBatch(ctx, s.rows)
		} else {
			err = s.store.CommitBatch(ctx, s.rows)
		}
		if err != nil {
			s.failed = true
			return search.CommitPoint{}, err
		}
		s.rows = s.rows[:0]
	}
	if s.group {
		if err := s.store.CommitStaged(ctx); err != nil {
			s.failed = true
			return search.CommitPoint{}, err
		}
	}
	boundary := s.store.Boundary()
	return search.CommitPoint{Generation: s.store.Identity().Generation, Offset: boundary.IndexBytes, Rows: boundary.Rows, Matches: boundary.Matches}, nil
}

// SaveCheckpoint проверяет соответствие c реальному store Boundary до controlled
// atomic Save. ctx ограничивает I/O; возвращает ошибку версии/durability без UI publish.
func (s *SearchResultSink) SaveCheckpoint(ctx context.Context, c search.Checkpoint) error {
	if s == nil || ctx == nil || s.inLine || s.failed {
		return ErrInvalid
	}
	boundary := s.store.Boundary()
	if c.StoreGeneration != s.store.Identity().Generation || c.CommittedStoreOffset != boundary.IndexBytes || c.ConfirmedRows != boundary.Rows {
		return search.ErrCheckpointCorrupt
	}
	if err := s.checkpoint.Save(ctx, c); err != nil {
		s.failed = true
		return err
	}
	return nil
}

// Restore допускает только заранее обследованную writable границу того же store.
// ctx задаёт отмену; checkpoint storage подтверждает сохранённый c. Другой index
// или неподтверждённый хвост не усекается этим методом автоматически.
func (s *SearchResultSink) Restore(ctx context.Context, c search.Checkpoint) error {
	if s == nil || ctx == nil || s.inLine || len(s.rows) != 0 {
		return ErrInvalid
	}
	boundary := s.store.Boundary()
	if c.StoreGeneration != s.store.Identity().Generation || c.CommittedStoreOffset != boundary.IndexBytes || c.ConfirmedRows != boundary.Rows {
		return search.ErrCheckpointCorrupt
	}
	if err := s.checkpoint.Restore(ctx, c); err != nil {
		return err
	}
	s.failed = false
	return nil
}

// Компилятор проверяет единый контракт writer и search job.
var _ search.JobSink = (*SearchResultSink)(nil)
