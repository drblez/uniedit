package search

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// jobTestSink моделирует только маленькую транзакционную выдачу unit-примеров;
// реальная bounded дисковая выдача проверяется integration/result_store_test.go.
type jobTestSink struct {
	point             CommitPoint
	pendingRows, hits uint64
	currentHits       uint64
	checkpoint        *Checkpoint
	failCheckpoint    bool
	restored          bool
	clock             time.Time
}

// BeginLine открывает очередной draft и продвигает управляемые часы.
func (s *jobTestSink) BeginLine(ctx context.Context, _ PreparedLine) error {
	s.currentHits = 0
	s.clock = s.clock.Add(5 * time.Second)
	return ctx.Err()
}

// Match принимает ровно один проверенный диапазон текущей строки.
func (s *jobTestSink) Match(ctx context.Context, m MappedMatch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.Range.Validate() != nil {
		return ErrInvalid
	}
	s.currentHits++
	return nil
}

// EndLine готовит только непустую строку и просит ограниченный flush после двух строк.
func (s *jobTestSink) EndLine(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.currentHits > 0 {
		s.pendingRows++
		s.hits += s.currentHits
	}
	s.currentHits = 0
	return s.pendingRows >= 2, nil
}

// AbortLine отбрасывает только неподтверждённую текущую строку.
func (s *jobTestSink) AbortLine() { s.currentHits = 0 }

// Commit продвигает durable boundary; последний checkpoint остаётся отдельным барьером.
func (s *jobTestSink) Commit(ctx context.Context) (CommitPoint, error) {
	if err := ctx.Err(); err != nil {
		return CommitPoint{}, err
	}
	if s.pendingRows > 0 {
		s.point.Rows += s.pendingRows
		s.point.Matches += s.hits
		s.point.Offset += 96
		s.pendingRows, s.hits = 0, 0
	}
	return s.point, nil
}

// SaveCheckpoint моделирует независимый отказ manifest после успешного Commit.
func (s *jobTestSink) SaveCheckpoint(ctx context.Context, c Checkpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.failCheckpoint {
		return ErrResource
	}
	copy := c
	s.checkpoint = &copy
	return nil
}

// Restore принимает только последнюю проверенную границу и не повторяет прежние строки.
func (s *jobTestSink) Restore(ctx context.Context, c Checkpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.StoreGeneration != s.point.Generation || c.CommittedStoreOffset != s.point.Offset || c.ConfirmedRows != s.point.Rows {
		return ErrCheckpointCorrupt
	}
	s.pendingRows, s.hits, s.currentHits = 0, 0, 0
	s.restored = true
	return nil
}

// testFileJob связывает реальные matcher/decoder/hash/checkpoint с маленьким sink.
func testFileJob(t *testing.T, text string, sink *jobTestSink) Job {
	t.Helper()
	version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: uint64(len(text))}
	input, err := NewFileInput(SearchVersion{DocumentID: 2, Source: &version}, 4, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, prefixReader(text), func(ctx context.Context) error { return ctx.Err() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	budget := &testAdmission{limit: 64 << 20}
	matcher, err := NewMatcher(t.Context(), SearchRequest{Pattern: "ERROR", CaseSensitive: true}, budget.reserve)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(matcher.Close)
	return Job{Request: SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: CurrentScope, Versions: []SearchVersion{input.Version}}, Input: input, Sink: sink, Now: func() time.Time { return sink.clock }, ScanLine: func(ctx context.Context, line PreparedLine, emit func(Match) error) error {
		return matcher.ScanStream(ctx, func(send func([]byte) error) error { return line.Stream(ctx, send) }, emit)
	}}
}

// TestSearchJobHasNoTotalDeadlineAndExactDurableCounts моделирует 500 с полезной
// работы с быстрыми отдельными вызовами: общий regexp cutoff не применяется.
func TestSearchJobHasNoTotalDeadlineAndExactDurableCounts(t *testing.T) {
	sink := &jobTestSink{point: CommitPoint{Generation: 1, Offset: 64}, clock: time.Unix(100, 0)}
	job := testFileJob(t, strings.Repeat("ERROR ERROR\r\n", 100), sink)
	progress := 0
	job.Progress = func(p JobProgress) error {
		progress++
		if p.Rows > 100 || p.Matches > 200 {
			t.Fatal(p)
		}
		return nil
	}
	report, err := job.Run(t.Context())
	if err != nil || !report.Completed || report.Progress.Rows != 100 || report.Progress.Matches != 200 || report.Checkpoint == nil || report.Checkpoint.ConfirmedRaw != job.Input.Bytes || progress != 100 {
		t.Fatal(report, progress, err)
	}
	job.Resume = report.Checkpoint
	report, err = job.Run(t.Context())
	if err != nil || !report.Completed || !sink.restored || report.Progress.Rows != 100 || report.Progress.Matches != 200 {
		t.Fatal(report, err)
	}
}

// TestSearchJobTimeLimitKeepsPriorCheckpoint не применяет draft текущей строки
// после ошибки matcher и повторяет только неподтверждённый хвост при Resume.
func TestSearchJobTimeLimitKeepsPriorCheckpoint(t *testing.T) {
	sink := &jobTestSink{point: CommitPoint{Generation: 1, Offset: 64}, clock: time.Unix(100, 0)}
	job := testFileJob(t, "ERROR\nERROR\nERROR\n", sink)
	scan := job.ScanLine
	timeLimit := errors.New("TimeLimit")
	job.ScanLine = func(ctx context.Context, line PreparedLine, emit func(Match) error) error {
		if line.Number == 2 {
			return timeLimit
		}
		return scan(ctx, line, emit)
	}
	report, err := job.Run(t.Context())
	if !errors.Is(err, timeLimit) || report.Completed || report.Checkpoint == nil || report.Checkpoint.ConfirmedRows != 1 || sink.currentHits != 0 {
		t.Fatal(report, err)
	}
	job.ScanLine, job.Resume = scan, report.Checkpoint
	report, err = job.Run(t.Context())
	if err != nil || !report.Completed || report.Progress.Rows != 3 || report.Progress.Matches != 3 {
		t.Fatal(report, err)
	}
}

// TestSearchJobManifestFailureIsNotCompleted отделяет durable store batch от
// ещё не подтверждённого search checkpoint, запрещая ложный успех.
func TestSearchJobManifestFailureIsNotCompleted(t *testing.T) {
	sink := &jobTestSink{point: CommitPoint{Generation: 1, Offset: 64}, clock: time.Unix(100, 0), failCheckpoint: true}
	job := testFileJob(t, "ERROR\n", sink)
	report, err := job.Run(t.Context())
	if !errors.Is(err, ErrResource) || report.Completed || report.Checkpoint != nil || report.Progress.Rows != 0 {
		t.Fatal(report, err)
	}
}
