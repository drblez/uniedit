package source

import (
	"context"
	"encoding/json"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"testing"
)

func TestSparseAnchorsPreserveDecoderCarryAndRemainBounded(t *testing.T) {
	origin := AnchorOrigin{RootID: 1}
	index, err := NewSparseIndex(origin, 3*512)
	if err != nil {
		t.Fatal(err)
	}
	decoder, _ := NewDecoder(document.UTF8, false)
	lines := NewLineCounter(1, 0)
	for i := 0; i < 12; i++ {
		err = decoder.Feed(context.Background(), []byte{'A'}, false, func(r DecodedRune) error { _, _, err := lines.Feed(r); return err })
		if err != nil {
			t.Fatal(err)
		}
		state := decoder.Checkpoint()
		line := lines.State()
		anchor := SparseAnchor{Origin: origin, RawOffset: state.InputOffset, UTF8Offset: state.UTF8Offset, CompletedLines: document.Count{Known: true}, CurrentLineStart: line.LineStart, Decoder: state, Lines: line}
		if err = index.Add(anchor); err != nil {
			t.Fatal(err)
		}
	}
	if index.CacheBytes() > 3*512 {
		t.Fatal("кэш опор превысил бюджет", index.CacheBytes())
	}
	if anchor, ok, err := index.Before(origin, 11); err != nil || !ok || anchor.RawOffset != 11 {
		t.Fatal(anchor, ok, err)
	}
	if _, ok, err := index.Before(origin, 1); err != nil || ok {
		t.Fatal("вытесненная опора выдана за доступную", ok, err)
	}
	if _, _, err = index.Before(AnchorOrigin{RootID: 2}, 11); !errors.Is(err, ErrStaleSource) {
		t.Fatal("чужая опора принята", err)
	}
}

func TestSparseAnchorKeepsPendingCRAndPartialUTF8(t *testing.T) {
	decoder, _ := NewDecoder(document.UTF8, false)
	lines := NewLineCounter(1, 0)
	if err := decoder.Feed(context.Background(), []byte{'\r', 0xf0, 0x9f}, false, func(r DecodedRune) error { _, _, err := lines.Feed(r); return err }); err != nil {
		t.Fatal(err)
	}
	state, line := decoder.Checkpoint(), lines.State()
	anchor := SparseAnchor{Origin: AnchorOrigin{RootID: 1}, RawOffset: 3, UTF8Offset: state.UTF8Offset, CompletedLines: document.Count{Known: true}, CurrentLineStart: line.LineStart, Decoder: state, Lines: line, PendingCR: line.PendingCR}
	if err := anchor.Validate(); err != nil {
		t.Fatal(err)
	}
	anchor.CompletedLines.Value = 10
	if err := anchor.Validate(); err == nil {
		t.Fatal("несогласованный номер строки принят")
	}
}

func TestSparseAnchorOriginCannotMixRootAndSourceVersions(t *testing.T) {
	_, err := NewSparseIndex(AnchorOrigin{RootID: 1, SourceVersion: SourceVersion{Generation: 1, Identity: FileIdentity{System: "Linux", FileLow: 1}}}, 1024)
	if !errors.Is(err, ErrInvalidSource) {
		t.Fatal("неоднозначная версия anchor принята", err)
	}
}

// FuzzSparseAnchorStates проверяет несогласованные metadata индекса/decoder/lines
// до вставки; отказ не создаёт фиктивную опору и не превышает bounded cache.
func FuzzSparseAnchorStates(f *testing.F) {
	decoder, _ := NewDecoder(document.UTF8, false)
	lines := NewLineCounter(1, 0)
	if err := decoder.Feed(context.Background(), []byte("a\n"), false, func(r DecodedRune) error { _, _, err := lines.Feed(r); return err }); err != nil {
		f.Fatal(err)
	}
	state, line := decoder.Checkpoint(), lines.State()
	valid := SparseAnchor{Origin: AnchorOrigin{RootID: 1}, RawOffset: state.InputOffset, UTF8Offset: state.UTF8Offset, CompletedLines: document.Count{Known: true, Value: line.Line - 1}, CurrentLineStart: line.LineStart, Decoder: state, Lines: line, PendingCR: line.PendingCR}
	seed, err := json.Marshal(valid)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)

	f.Add([]byte(`{"RawOffset":18446744073709551615}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		var anchor SparseAnchor
		if json.Unmarshal(data, &anchor) != nil {
			return
		}
		index, err := NewSparseIndex(AnchorOrigin{RootID: 1}, 4096)
		if err != nil {
			t.Fatal(err)
		}
		err = index.Add(anchor)
		if index.CacheBytes() > 4096 {
			t.Fatal("unbounded index")
		}
		if err == nil && anchor.Validate() != nil {
			t.Fatal("unvalidated anchor")
		}
	})
}
