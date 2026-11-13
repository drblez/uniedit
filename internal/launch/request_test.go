package launch

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

// TestRequestRoundTrip проверяет Unicode, пробелы и буквальный синтаксис имени.
func TestRequestRoundTrip(t *testing.T) {
	base := t.TempDir()
	original := Request{Paths: []string{"журнал с пробелами.log", "--read-only", "a;&.txt"}, ReadOnly: true, Browse: true}
	r, err := original.Absolute(base)
	if err != nil {
		t.Fatal(err)
	}
	if original.Paths[0] != "журнал с пробелами.log" {
		t.Fatal("аргументы изменены")
	}
	for _, p := range r.Paths {
		if !filepath.IsAbs(p) {
			t.Fatal("не абсолютный путь")
		}
	}
	b, err := encode(r)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := decode(b)
	if err != nil || !reflect.DeepEqual(r, actual) {
		t.Fatal(actual, err)
	}
}

// TestRequestRejectsUnsafeFrames проверяет закрытую схему и предел до использования пути.
func TestRequestRejectsUnsafeFrames(t *testing.T) {
	for _, b := range [][]byte{nil, []byte(`null`), []byte(`{"paths":["relative"]}`), []byte(`{"command":"calc.exe"}`), []byte(`{} {}`), []byte(`{"paths":["https://host/file"]}`), bytes.Repeat([]byte(" "), maxRequestBytes+1)} {
		if _, err := decode(b); !errors.Is(err, ErrRequest) {
			t.Fatalf("неверная схема принята: %v", err)
		}
	}
	if _, err := (Request{Paths: []string{"bad\x00name"}}).Absolute(t.TempDir()); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
}
