package source

import (
	"context"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestMixedEOLPreservesRawTerminatorsAcrossChunks(t *testing.T) {
	decoder, _ := NewDecoder(document.UTF8, false)
	lines := NewLineCounter(1, 0)
	var endings []LineEnding
	emit := func(value DecodedRune) error {
		ending, ok, err := lines.Feed(value)
		if err != nil {
			return err
		}
		if ok {
			endings = append(endings, ending)
		}
		return nil
	}
	for _, b := range []byte("a\r\nb\rc\nd\r") {
		if err := decoder.Feed(context.Background(), []byte{b}, false, emit); err != nil {
			t.Fatal(err)
		}
	}
	if err := decoder.Feed(context.Background(), nil, true, emit); err != nil {
		t.Fatal(err)
	}
	if ending, ok, err := lines.Finish(); err != nil {
		t.Fatal(err)
	} else if ok {
		endings = append(endings, ending)
	}
	if len(endings) != 4 {
		t.Fatal(endings)
	}
	for i, wanted := range []document.EOL{document.CRLF, document.CR, document.LF, document.CR} {
		if endings[i].Kind != wanted || endings[i].Line != uint64(i+1) {
			t.Fatal(endings)
		}
	}
	if lines.State().Line != 5 || lines.State().PendingCR {
		t.Fatal(lines.State())
	}
}

func TestLineCounterCheckpointDoesNotInventLFAtFragmentBoundary(t *testing.T) {
	lines := NewLineCounter(17, 100)
	if _, ok, err := lines.Feed(DecodedRune{Value: '\r', RawStart: 100, RawEnd: 101}); err != nil || ok {
		t.Fatal(ok, err)
	}
	restored, err := RestoreLineCounter(lines.State())
	if err != nil {
		t.Fatal(err)
	}
	ending, ok, err := restored.Feed(DecodedRune{Value: '\n', RawStart: 101, RawEnd: 102})
	if err != nil || !ok || ending.Kind != document.CRLF || ending.Line != 17 || ending.NextLineStart != 102 {
		t.Fatal(ending, ok, err)
	}
}
