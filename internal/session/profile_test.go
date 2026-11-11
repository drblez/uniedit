package session

import (
	"reflect"
	"testing"
)

// TestProfileJournalRestoreAndBrokenTail проверяет durable настройки и запрет
// записи поверх спорного хвоста; в journal отсутствуют document/query объекты.
func TestProfileJournalRestoreAndBrokenTail(t *testing.T) {
	b := &walBytes{}
	j, p, err := OpenProfileJournal(t.Context(), b)
	if err != nil || p.Name != "Classic" {
		t.Fatal(p, err)
	}
	p = DefaultProfile("ISPF Enhanced")
	p.Shortcuts[5] = "Ctrl+Shift+F2"
	if err = j.Append(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	_, restored, err := OpenProfileJournal(t.Context(), b)
	if err != nil || !reflect.DeepEqual(restored, p) {
		t.Fatal(restored, err)
	}
	good := append([]byte(nil), b.data...)
	b.data = append(b.data, []byte("UPR1")...)
	broken, last, err := OpenProfileJournal(t.Context(), b)
	if err == nil || !reflect.DeepEqual(last, p) {
		t.Fatal(last, err)
	}
	if broken.Append(t.Context(), DefaultProfile("Classic")) == nil {
		t.Fatal("overwrote disputed tail")
	}
	b.data = good
	b.data[len(good)-1] ^= 1
	if _, _, err = OpenProfileJournal(t.Context(), b); err == nil {
		t.Fatal("corruption accepted")
	}
}

// TestProfileDialogsSchemaTwo проверяет запомненные значения панелей: схема 2
// сохраняет их через journal, схема 1 читается без них, недопустимые значения отклоняются.
func TestProfileDialogsSchemaTwo(t *testing.T) {
	b := &walBytes{}
	j, _, err := OpenProfileJournal(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	p := DefaultProfile("Classic")
	p.Dialogs = map[string]map[string]any{"full-search-dialog": {"search-regexp": true, "search-encoding": "UTF-8", "search-seconds": float64(45)}}
	if err = j.Append(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if _, restored, err := OpenProfileJournal(t.Context(), b); err != nil || !reflect.DeepEqual(restored.Dialogs, p.Dialogs) {
		t.Fatal(restored, err)
	}
	if _, err = DecodeProfile([]byte(`{"schema":1,"name":"Classic","panels":{"dock":"bottom"},"shortcuts":{},"conflict_policy":"reject"}`)); err != nil {
		t.Fatal("schema 1", err)
	}
	for _, data := range []string{
		`{"schema":1,"name":"Classic","panels":{"dock":"bottom"},"shortcuts":{},"conflict_policy":"reject","dialogs":{"a":{"b":true}}}`,
		`{"schema":2,"name":"Classic","panels":{"dock":"bottom"},"shortcuts":{},"conflict_policy":"reject","dialogs":{"a":{"b":[1]}}}`,
	} {
		if _, err = DecodeProfile([]byte(data)); err == nil {
			t.Fatal("accepted", data)
		}
	}
}
