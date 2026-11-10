package view

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"io"
	"math"
	"testing"
	"time"
)

// errFilterMatched останавливает поиск после первого literal hit, не режет строку.
var errFilterMatched = errors.New("predicate matched")

// filterTestInput использует общий strict scanner; source/hash остаются независимыми.
func filterTestInput(t *testing.T, encoding document.Encoding, text string) (search.JobInput, *visibilityMemoryFile) {
	t.Helper()
	format := document.Format{Encoding: encoding, InsertionEOL: document.LF, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE}
	encoder, err := source.NewEncoder(encoding, format.BOM)
	if err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	for offset := 0; offset < len(text) || offset == 0; {
		end := min(offset+16<<10, len(text))
		if err = encoder.Feed(t.Context(), []byte(text[offset:end]), end == len(text), func(p []byte) error { _, err := data.Write(p); return err }); err != nil {
			t.Fatal(err)
		}
		if end == len(text) {
			break
		}
		offset = end
	}
	raw := &visibilityMemoryFile{data: append([]byte(nil), data.Bytes()...)}
	version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: uint64(len(raw.data))}
	input, err := search.NewFileInput(search.SearchVersion{DocumentID: 1, RootID: 11, Revision: 2, Source: &version}, 11, format, raw, func(ctx context.Context) error { return ctx.Err() }, &visibilityMemoryFile{})
	if err != nil {
		t.Fatal(err)
	}
	return input, raw
}

// filterTestMatch подключает production matcher к полной PreparedLine.
func filterTestMatch(ctx context.Context, line search.PreparedLine, predicate LinePredicate) (bool, error) {
	matcher, err := search.NewMatcher(ctx, search.SearchRequest{Pattern: predicate.Pattern, CaseSensitive: predicate.CaseSensitive}, func(context.Context, uint64) (func(), error) { return func() {}, nil })
	if err != nil {
		return false, err
	}
	defer matcher.Close()
	found := false
	err = matcher.ScanPrepared(ctx, line, func(search.Match) error { found = true; return errFilterMatched })
	if errors.Is(err, errFilterMatched) {
		err = nil
	}
	return found, err
}

// filterTestJob строит core draft, сохраняя checkpoint через настоящий codec.
func filterTestJob(t *testing.T, input search.JobInput, chain FilterChain) (FilterJob, *visibilityMemoryFile, *visibilityMemoryFile) {
	t.Helper()
	data, directory := &visibilityMemoryFile{}, &visibilityMemoryFile{}
	writer, err := NewVisibilityDraft(t.Context(), VisibilityIdentity{FilterID: chain.ID, Generation: 7, RootID: chain.RootID, Revision: chain.Revision}, data, directory)
	if err != nil {
		t.Fatal(err)
	}
	job := FilterJob{Chain: chain, Input: input, Core: writer, Match: filterTestMatch, Space: func(context.Context, uint64) error { return nil }, Save: func(_ context.Context, cp FilterCheckpoint) error {
		encoded, err := EncodeFilterCheckpoint(cp)
		if err != nil {
			return err
		}
		_, err = DecodeFilterCheckpoint(encoded)
		return err
	}}
	return job, data, directory
}

// TestFilterJobOnlyContextThenExclusions проверяет полную исходную область,
// пересечение и порядок context→manual; скрытое не меняет исходные bytes.
func TestFilterJobOnlyContextThenExclusions(t *testing.T) {
	input, raw := filterTestInput(t, document.UTF8, "alpha\nERROR disk\nnear\nERROR net\nlast\n")
	before := sha256.Sum256(raw.data)
	chain, _ := NewFilterChain(3, 11, 2)
	chain, _ = chain.Only(LinePredicate{Pattern: "ERROR", CaseSensitive: true})
	chain, _ = chain.Only(LinePredicate{Pattern: "disk", CaseSensitive: true})
	chain, _ = chain.Context(1)
	job, _, _ := filterTestJob(t, input, chain)
	built, err := job.Run(t.Context(), nil)
	if err != nil || built.Core == nil {
		t.Fatal(err)
	}
	if stats := built.Core.Stats(); stats.Lines != 6 || stats.Visible != 1 {
		t.Fatal("core intersection/EOF", stats)
	}
	manualID := VisibilityIdentity{FilterID: 3, Generation: 8, RootID: 11, Revision: 2}
	manual, _, _ := visibilityFromOracle(t, []bool{false, false, true, false, false, false}, manualID)
	chain, err = chain.Excluded(manualID)
	if err != nil {
		t.Fatal(err)
	}
	output, err := NewVisibilityWriter(t.Context(), VisibilityIdentity{FilterID: 3, Generation: 9, RootID: 11, Revision: 2}, 6, &visibilityMemoryFile{}, &visibilityMemoryFile{})
	if err != nil {
		t.Fatal(err)
	}
	visible, err := ApplyFilterVisibility(t.Context(), chain, built.Core, manual, output, func(context.Context, uint64) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if visible.Stats().Visible != 2 {
		t.Fatal(visible.Stats())
	}
	for ordinal, want := range []uint64{1, 2} {
		got, err := visible.Select(t.Context(), uint64(ordinal+1))
		if err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	if sha256.Sum256(raw.data) != before || raw.writes != 0 {
		t.Fatal("filter changed source")
	}
}

// TestFilterJobCheckpointResumeAndAllCodecs проверяет carry/EOL/EOF номера,
// exact Sync restore, независимый SHA prefix и отсутствие повторных строк.
func TestFilterJobCheckpointResumeAndAllCodecs(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		input, raw := filterTestInput(t, encoding, "a\r\nERROR\rb\nERROR\n")
		chain, _ := NewFilterChain(3, 11, 2)
		chain, _ = chain.Only(LinePredicate{Pattern: "ERROR", CaseSensitive: true})
		job, data, directory := filterTestJob(t, input, chain)
		ticks := int64(0)
		job.Now = func() time.Time { ticks++; return time.Unix(ticks, 0) }
		job.Progress = func(p FilterProgress) error {
			if p.Lines >= 2 {
				return ErrFilterPaused
			}
			return nil
		}
		stopped, err := job.Run(t.Context(), nil)
		if !errors.Is(err, ErrFilterPaused) || stopped.Checkpoint == nil || stopped.Core != nil {
			t.Fatal(encoding, err, stopped)
		}
		cp := *stopped.Checkpoint
		savedData := append([]byte(nil), data.data[:cp.Core.DataEnd]...)
		savedDirectory := append([]byte(nil), directory.data[:cp.Core.DirectoryEnd]...)
		encoded, err := EncodeFilterCheckpoint(cp)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeFilterCheckpoint(encoded)
		if err != nil {
			t.Fatal(err)
		}
		writer, err := ResumeVisibilityDraft(t.Context(), decoded.Core, data, directory)
		if err != nil {
			t.Fatal(encoding, err)
		}
		job.Core = writer
		job.Progress = nil
		resumed, err := job.Run(t.Context(), &decoded)
		if err != nil || resumed.Core == nil {
			t.Fatal(encoding, err)
		}
		if stats := resumed.Core.Stats(); stats.Lines != 5 || stats.Visible != 2 {
			t.Fatal(encoding, stats)
		}
		for i, want := range []uint64{2, 4} {
			got, err := resumed.Core.Select(t.Context(), uint64(i+1))
			if err != nil || got != want {
				t.Fatal(encoding, got, want, err)
			}
		}
		// A different raw prefix with otherwise identical declared metadata is stale.
		raw.data[0] ^= 1
		fresh, err := ResumeVisibilityDraft(t.Context(), cp.Core, &visibilityMemoryFile{data: savedData}, &visibilityMemoryFile{data: savedDirectory})
		if err != nil {
			t.Fatal("could not restore stale-prefix fixture", err)
		}
		{
			job.Core = fresh
			if _, err = job.Run(t.Context(), &cp); !errors.Is(err, source.ErrStaleSource) {
				t.Fatal("changed prefix resumed", err)
			}
		}
	}
}

// TestFilterContextAcrossPagesAndHugeN проверяет seam 65536/65537, единичные
// соседние строки, нулевой/MaxUint64 контекст и отсутствие дублей при пересечениях.
func TestFilterContextAcrossPagesAndHugeN(t *testing.T) {
	oracle := make([]bool, 65540)
	oracle[65534] = true
	oracle[65537] = true
	core, _, _ := visibilityFromOracle(t, oracle)
	chain, _ := NewFilterChain(3, 11, 2)
	chain, _ = chain.Only(LinePredicate{Pattern: "x"})
	for _, n := range []uint64{0, 1, 3, 10001, math.MaxUint64} {
		current, _ := chain.Context(n)
		writer, err := NewVisibilityWriter(t.Context(), VisibilityIdentity{FilterID: 3, Generation: 9, RootID: 11, Revision: 2}, uint64(len(oracle)), &visibilityMemoryFile{}, &visibilityMemoryFile{})
		if err != nil {
			t.Fatal(err)
		}
		result, err := ApplyFilterVisibility(t.Context(), current, core, nil, writer, func(context.Context, uint64) error { return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		var total uint64
		for index := range oracle {
			line := uint64(index + 1)
			want := false
			for _, match := range []uint64{65535, 65538} {
				distance := line - min(line, match)
				if line < match {
					distance = match - line
				}
				want = want || distance <= n
			}
			got, err := result.Contains(t.Context(), line)
			if err != nil || got != want {
				t.Fatal(n, line, got, want, err)
			}
			if want {
				total++
			}
		}
		if result.Stats().Visible != total {
			t.Fatal("duplicate context", n, result.Stats())
		}
	}
}

// TestFilterJobCancelQuotaAndCorruptCheckpoint не публикует часть root и не
// повторяет failed writer; повреждённая контрольная точка отвергается до чтения.
func TestFilterJobCancelQuotaAndCorruptCheckpoint(t *testing.T) {
	input, _ := filterTestInput(t, document.UTF8, "ERROR\nnext\n")
	chain, _ := NewFilterChain(3, 11, 2)
	chain, _ = chain.Only(LinePredicate{Pattern: "ERROR"})
	job, _, _ := filterTestJob(t, input, chain)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := job.Run(ctx, nil)
	if !errors.Is(err, context.Canceled) || result.Core != nil {
		t.Fatal(err)
	}
	job, _, _ = filterTestJob(t, input, chain)
	job.Space = func(context.Context, uint64) error { return io.ErrShortWrite }
	result, err = job.Run(t.Context(), nil)
	if !errors.Is(err, io.ErrShortWrite) || result.Core != nil {
		t.Fatal("quota published", err)
	}
	job, _, _ = filterTestJob(t, input, chain)
	done, err := job.Run(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeFilterCheckpoint(*done.Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if _, err = DecodeFilterCheckpoint(data); err == nil {
		t.Fatal("corrupt checkpoint accepted")
	}
}
