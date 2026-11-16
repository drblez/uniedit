package qt

import (
	"encoding/binary"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

func TestTabStatePreservesUint64CoordinatesAndRejectsMalformedMetadata(t *testing.T) {
	state := TabState{Styling: StyleStorage, Title: "Юникод & <имя>", Format: document.Format{Encoding: document.UTF8, BOM: true, InsertionEOL: document.CRLF}, Mode: document.EditWindowed, Dirty: true, ReadOnly: true, Line: document.Count{Known: true, Value: 1<<53 + 1}, Column: document.Count{Known: true, Value: 7}}
	data, err := state.Payload()
	if err != nil || binary.LittleEndian.Uint16(data) != 3 || data[2] != 31 || data[3] != 1 || data[4] != 2 || data[5] != 3 || data[6] != byte(StyleStorage) || data[7] != 0 || binary.LittleEndian.Uint64(data[8:16]) != state.Line.Value || string(data[32:]) != state.Title {
		t.Fatal(data, err)
	}
	for _, change := range []func(*TabState){func(s *TabState) { s.Styling = StyleUnavailable + 1 }, func(s *TabState) { s.Language = 255 }, func(s *TabState) { s.Title = "\xff" }, func(s *TabState) { s.Title = "a\x00b" }, func(s *TabState) { s.Line = document.Count{Known: true} }, func(s *TabState) { s.Column.Known = false }, func(s *TabState) { s.Mode = document.Browse; s.ReadOnly = false }, func(s *TabState) { s.Format.Encoding = document.CP1251 }} {
		bad := state
		change(&bad)
		if _, err := bad.Payload(); err == nil {
			t.Fatal("malformed metadata принята", bad)
		}
	}
	for _, action := range []uint64{SaveAction, CopyAction, OpenAction, CloseTabAction, LanguageAction} {
		capability, err := ActionCapability(action)
		if err != nil || capability != uint64(1)<<action {
			t.Fatal(action, capability, err)
		}
	}
	if _, err := ActionCapability(64); err == nil {
		t.Fatal("overflow capability принят")
	}
}
