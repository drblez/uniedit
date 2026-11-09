package source

import (
	"bytes"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestInsertionEOLPreservesCharactersAcrossEveryCut проверяет CRLF на каждой
// границе chunks, самостоятельный CR и EOF без добавления лишней строки.
func TestInsertionEOLPreservesCharactersAcrossEveryCut(t *testing.T) {
	input := []byte("α\r\nб\n🙂\rZ\r")
	for _, ending := range []document.EOL{document.LF, document.CRLF, document.CR} {
		separator := string(ending)
		switch ending {
		case document.LF:
			separator = "\n"
		case document.CRLF:
			separator = "\r\n"
		case document.CR:
			separator = "\r"
		}
		want := "α" + separator + "б" + separator + "🙂" + separator + "Z" + separator
		for cut := 0; cut <= len(input); cut++ {
			normalizer := InsertionEOL{Ending: ending}
			var output bytes.Buffer
			emit := func(data []byte) error { _, err := output.Write(data); return err }
			if err := normalizer.Feed(input[:cut], false, emit); err != nil {
				t.Fatal(err)
			}
			if err := normalizer.Feed(input[cut:], true, emit); err != nil {
				t.Fatal(err)
			}
			if output.String() != want {
				t.Fatal(ending, cut, output.String())
			}
		}
	}
}
