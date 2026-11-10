package view

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestFilterExclusionFrozenScope не распространяет EXCLUDE на будущий контекст;
// прежние ручные исключения сохраняются при следующей команде.
func TestFilterExclusionFrozenScope(t *testing.T) {
	input, _ := filterTestInput(t, document.UTF8, "hit\nhit\nhit\nhit")
	chain, _ := NewFilterChain(3, 11, 2)
	chain, _ = chain.Only(LinePredicate{Pattern: "hit"})
	previousID := VisibilityIdentity{FilterID: 3, Generation: 8, RootID: 11, Revision: 2}
	previous, _, _ := visibilityFromOracle(t, []bool{true, false, false, false}, previousID)
	chain, _ = chain.Excluded(previousID)
	visibleID := previousID
	visibleID.Generation = 9
	visible, _, _ := visibilityFromOracle(t, []bool{false, true, false, false}, visibleID)
	job, _, _ := filterTestJob(t, input, chain)
	result, err := (FilterExclusionJob{Job: job, Predicate: LinePredicate{Pattern: "hit"}, Visible: visible, Previous: previous}).Run(t.Context(), nil)
	if err != nil || result.Core == nil {
		t.Fatal(err)
	}
	for index, want := range []bool{true, true, false, false} {
		got, err := result.Core.Contains(t.Context(), uint64(index+1))
		if err != nil || got != want {
			t.Fatal(index, got, want, err)
		}
	}
	if result.Core.Stats().Visible != 2 {
		t.Fatal(result.Core.Stats())
	}
}

// TestFilterJobEOFResume проверяет повтор после последней физической и пустой
// логической строки: ни пропущенного EOF, ни дополнительного номера.
func TestFilterJobEOFResume(t *testing.T) {
	for _, text := range []string{"", "x", "x\n", "x\r\n", "\n\n"} {
		t.Run(strings.ReplaceAll(text, "\n", "LF"), func(t *testing.T) {
			input, _ := filterTestInput(t, document.UTF8, text)
			chain, _ := NewFilterChain(3, 11, 2)
			job, data, directory := filterTestJob(t, input, chain)
			ticks := int64(0)
			job.Now = func() time.Time { ticks++; return time.Unix(ticks, 0) }
			job.Progress = func(p FilterProgress) error {
				if p.Bytes == input.Bytes {
					return ErrFilterPaused
				}
				return nil
			}
			stopped, err := job.Run(t.Context(), nil)
			if !errors.Is(err, ErrFilterPaused) || stopped.Checkpoint == nil {
				t.Fatal(err, stopped)
			}
			writer, err := ResumeVisibilityDraft(t.Context(), stopped.Checkpoint.Core, data, directory)
			if err != nil {
				t.Fatal(err)
			}
			job.Core = writer
			job.Progress = nil
			result, err := job.Run(t.Context(), stopped.Checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			want := uint64(strings.Count(text, "\n") + 1)
			if result.Core.Stats().Lines != want || result.Core.Stats().Visible != want {
				t.Fatal(text, result.Core.Stats(), want)
			}
		})
	}
}

// TestFilterJobFullPageResumeAndFailedBarrier проверяет реальный page boundary,
// отказ Save/Sync и запрет неявного удаления неподтверждённого хвоста.
func TestFilterJobFullPageResumeAndFailedBarrier(t *testing.T) {
	input, _ := filterTestInput(t, document.UTF8, strings.Repeat("x\n", 65540))
	chain, _ := NewFilterChain(3, 11, 2)
	job, data, directory := filterTestJob(t, input, chain)
	job.Now = func() time.Time { return time.Unix(int64(job.Core.written), 0) }
	job.Progress = func(p FilterProgress) error {
		if p.Lines >= 65536 {
			return ErrFilterPaused
		}
		return nil
	}
	stopped, err := job.Run(t.Context(), nil)
	if !errors.Is(err, ErrFilterPaused) || stopped.Checkpoint == nil || stopped.Checkpoint.Core.Pages != 1 {
		t.Fatal(err, stopped)
	}
	cp := *stopped.Checkpoint
	data.data = append(data.data, 0)
	if _, err = ResumeVisibilityDraft(t.Context(), cp.Core, data, directory); !errors.Is(err, ErrVisibilityCorrupt) {
		t.Fatal("tail accepted", err)
	}
	data.data = data.data[:len(data.data)-1]
	writer, err := ResumeVisibilityDraft(t.Context(), cp.Core, data, directory)
	if err != nil {
		t.Fatal(err)
	}
	job.Core = writer
	job.Progress = nil
	result, err := job.Run(t.Context(), &cp)
	if err != nil || result.Core.Stats().Lines != 65541 {
		t.Fatal(err, result.Progress)
	}
	for _, failure := range []string{"save", "sync"} {
		t.Run(failure, func(t *testing.T) {
			input, _ := filterTestInput(t, document.UTF8, "x\n")
			job, data, _ := filterTestJob(t, input, chain)
			if failure == "sync" {
				data.syncErr = io.ErrShortWrite
			} else {
				job.Save = func(context.Context, FilterCheckpoint) error { return io.ErrShortWrite }
			}
			result, err := job.Run(t.Context(), nil)
			if !errors.Is(err, io.ErrShortWrite) || result.Core != nil || result.Checkpoint != nil {
				t.Fatal("failed barrier published", err, result)
			}
			if _, err = OpenVisibility(t.Context(), job.Core.header.identity, data, job.Core.directory, 0); err == nil {
				t.Fatal("draft became ready")
			}
		})
	}
}
