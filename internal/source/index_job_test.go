package source

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestIndexPolicyRequiresFiveMeasuredPairsAndYields проверяет paired median,
// консервативный старт и немедленную уступку foreground без выдуманных измерений.
func TestIndexPolicyRequiresFiveMeasuredPairsAndYields(t *testing.T) {
	p := NewIndexPolicy()
	if p.Snapshot().Allowed {
		t.Fatal("unmeasured background enabled")
	}
	for i := 0; i < 4; i++ {
		if err := p.RecordPair(time.Second, 1010*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	if p.Snapshot().Allowed {
		t.Fatal("less than five pairs")
	}
	if err := p.RecordPair(time.Second, 1010*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if !p.Snapshot().Allowed {
		t.Fatal(p.Snapshot())
	}
	p.SetForeground(true)
	if p.Snapshot().Allowed {
		t.Fatal("did not yield")
	}
	p.SetForeground(false)
	if !p.Snapshot().Allowed {
		t.Fatal("lost measured policy")
	}
	for range 5 {
		if err := p.RecordPair(time.Second, 1100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	if p.Snapshot().Allowed || p.Snapshot().Reason != "Regression" {
		t.Fatal(p.Snapshot())
	}
	if err := p.RecordPair(0, time.Second); err == nil {
		t.Fatal("fake duration accepted")
	}
}

// TestIndexJobUsesBoundedOptionalPassAndCanResume проверяет интервальные опоры,
// carry/CRLF, точные totals и продолжение из последней уже прочитанной позиции.
func TestIndexJobUsesBoundedOptionalPassAndCanResume(t *testing.T) {
	input := newFollowInput()
	input.append([]byte(strings.Repeat("я🙂\r\n", 200000) + "tail\r"))
	version := followVersion(input.descriptor, 1)
	origin := AnchorOrigin{SourceVersion: version}
	index, err := NewSparseIndex(origin, 4*512)
	if err != nil {
		t.Fatal(err)
	}
	policy := NewIndexPolicy()
	for range 5 {
		_ = policy.RecordPair(time.Second, time.Second)
	}
	job := IndexJob{Reader: input, Version: version, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Index: index, Policy: policy, Verify: func(ctx context.Context) error { return ctx.Err() }}
	ctx, cancel := context.WithCancel(t.Context())
	job.Progress = func(progress IndexProgress) error {
		if progress.Processed >= 128<<10 {
			cancel()
		}
		return nil
	}
	partial, err := job.Run(ctx, nil)
	if !errors.Is(err, context.Canceled) || partial.Ready || partial.Next == nil || input.maxRead > 64<<10 {
		t.Fatal(partial, err)
	}
	before := input.reads
	job.Progress = nil
	complete, err := job.Run(t.Context(), partial.Next)
	if err != nil || !complete.Ready || complete.Processed != version.Size || !complete.UTF8Bytes.Known || complete.UTF8Bytes.Value != version.Size || complete.LineBreaks.Value != 200001 || index.CacheBytes() > 4*512 {
		t.Fatal(complete, index.CacheBytes(), err)
	}
	if input.reads-before >= int(version.Size/(64<<10))+1 {
		t.Fatal("resume reread prefix")
	}
	policy.SetForeground(true)
	before = input.reads
	if _, err = job.Run(t.Context(), nil); !errors.Is(err, ErrIndexPaused) || input.reads != before {
		t.Fatal(input.reads, before, err)
	}
}

// TestIndexRecorderAcceptsOnlyNeededDecodedStates создаёт опору без чтения
// источника: это state того же decoder/line counter уже нужной операции.
func TestIndexRecorderAcceptsOnlyNeededDecodedStates(t *testing.T) {
	version := SourceVersion{Generation: 1, Identity: FileIdentity{System: "Linux", FileLow: 1}, Size: 100}
	origin := AnchorOrigin{SourceVersion: version}
	index, err := NewSparseIndex(origin, 1024)
	if err != nil {
		t.Fatal(err)
	}
	recorder, err := NewIndexRecorder(index, origin)
	if err != nil {
		t.Fatal(err)
	}
	decoder, _ := NewDecoder(document.UTF8, false)
	lines := NewLineCounter(1, 0)
	if err = decoder.Feed(t.Context(), []byte("a\r\nя"), false, func(r DecodedRune) error { _, _, err := lines.Feed(r); return err }); err != nil {
		t.Fatal(err)
	}
	if err = recorder.Observe(decoder.Checkpoint(), lines.State(), true); err != nil {
		t.Fatal(err)
	}
	anchor, ok, err := index.BeforeLine(origin, 2)
	if err != nil || !ok || anchor.CompletedLines.Value != 1 || anchor.RawOffset != 5 {
		t.Fatal(anchor, ok, err)
	}
	wrong := decoder.Checkpoint()
	wrong.InputOffset = 101
	if err = recorder.Observe(wrong, lines.State(), true); err == nil {
		t.Fatal("beyond source")
	}
}

// TestIndexJobEveryCodecAndStaleVerify проверяет total counters без предположения
// raw==UTF-8, BOM и отказ финального Verify без ложного Ready.
func TestIndexJobEveryCodecAndStaleVerify(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		text := "я\r\nb\rc\n"
		if encoding == document.CP1252 {
			text = "é\r\nb\rc\n"
		}
		format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.LF}
		encoder, err := NewEncoder(encoding, format.BOM)
		if err != nil {
			t.Fatal(err)
		}
		input := newFollowInput()
		if err = encoder.Feed(t.Context(), []byte(text), true, func(data []byte) error { input.append(data); return nil }); err != nil {
			t.Fatal(err)
		}
		version := followVersion(input.descriptor, 1)
		origin := AnchorOrigin{SourceVersion: version}
		index, err := NewSparseIndex(origin, 4096)
		if err != nil {
			t.Fatal(err)
		}
		job := IndexJob{Reader: input, Version: version, Format: format, Index: index, Verify: func(ctx context.Context) error { return ctx.Err() }}
		report, err := job.Run(t.Context(), nil)
		if err != nil || !report.Ready || report.LineBreaks.Value != 3 || report.UTF8Bytes.Value != uint64(len(text)) {
			t.Fatal(encoding, report, err)
		}
		calls := 0
		job.Verify = func(context.Context) error {
			calls++
			if calls > 1 {
				return ErrStaleSource
			}
			return nil
		}
		if report, err = job.Run(t.Context(), nil); !errors.Is(err, ErrStaleSource) || report.Ready {
			t.Fatal(encoding, report, err)
		}
	}
}

// TestManualIndexNeverFakesMeasuredPairs проверяет явную необязательную работу
// при Unmeasured и уступку foreground до ReadAt, не подставляя A/B длительности.
func TestManualIndexNeverFakesMeasuredPairs(t *testing.T) {
	input := newFollowInput()
	input.append([]byte("one\ntwo\n"))
	version := followVersion(input.descriptor, 1)
	index, err := NewSparseIndex(AnchorOrigin{SourceVersion: version}, 4096)
	if err != nil {
		t.Fatal(err)
	}
	policy := NewIndexPolicy()
	job := IndexJob{Reader: input, Version: version, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, Index: index, Policy: policy, Manual: true, Verify: func(context.Context) error { return nil }}
	progress, err := job.Run(t.Context(), nil)
	if err != nil || !progress.Ready || policy.Snapshot().Pairs != 0 || policy.Snapshot().Allowed {
		t.Fatal(progress, err, policy.Snapshot())
	}
	policy.SetForeground(true)
	reads := input.reads
	if _, err = job.Run(t.Context(), nil); !errors.Is(err, ErrIndexPaused) || reads != input.reads {
		t.Fatal("foreground did not win", err)
	}
}
