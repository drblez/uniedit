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
