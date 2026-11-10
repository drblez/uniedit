package qt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func TestEditFrameCopiesAndReleasesEveryOwnedPayload(t *testing.T) {
	bytes := make([]byte, 24)
	binary.LittleEndian.PutUint64(bytes, 2)
	binary.LittleEndian.PutUint64(bytes[8:], 5)
	binary.LittleEndian.PutUint64(bytes[16:], 9)
	for _, valid := range []bool{true, false} {
		payload, err := NewPayload(bytes)
		if err != nil {
			t.Fatal(err)
		}
		event := Event{Kind: EditBeginEvent, Status: OK, View: 1, DocumentID: 2, Revision: 1, WindowGeneration: 3, Arg0: 7, Arg1: 1, Payload: payload}
		if !valid {
			event.WindowGeneration = 0
		}
		frame, err := DecodeEditFrame(event)
		if valid && (err != nil || frame.Start != 2 || frame.End != 5 || frame.GroupID != 9) {
			t.Fatal(frame, err)
		}
		if !valid && err == nil {
			t.Fatal("malformed native proposal принят")
		}
		if _, err = ReadPayload(payload, 0, 1); err == nil {
			t.Fatal("owned payload остался после декодирования")
		}
	}
}

func TestBrowseFragmentPayloadIsBoundedAndOwned(t *testing.T) {
	text := []byte("я\r\n")
	data, err := BrowseFragmentPayload(999, 65536, 3, text)
	if err != nil || binary.LittleEndian.Uint64(data) != 999 || !bytes.Equal(data[24:], text) {
		t.Fatal(data, err)
	}
	text[0] = 'x'
	if data[24] == 'x' {
		t.Fatal("borrowed Go bytes пережили вызов")
	}
	for _, bad := range [][]byte{make([]byte, 65537), []byte("a\nb")} {
		if _, err = BrowseFragmentPayload(1, 0, 0, bad); err == nil {
			t.Fatal("malformed fragment принят")
		}
	}
	// Фрагмент — байты проекции, недопустимые в UTF-8 байты передаются как есть.
	projection := []byte{0xff, 0xed, 0xa0, 0x80}
	if data, err = BrowseFragmentPayload(1, 0, 0, projection); err != nil || !bytes.Equal(data[24:], projection) {
		t.Fatal(data, err)
	}
}

func TestActualABIAndOwnedPayload(t *testing.T) {
	info, err := QueryABI()
	if err != nil || info.Major != 1 || info.RequestBytes != 80 || info.EventBytes != 88 || info.HandleBytes != 8 {
		t.Fatal(info, err)
	}
	data := []byte{0, 0xff, 2, 3}
	handle, err := NewPayload(data)
	if err != nil {
		t.Fatal(err)
	}
	data[1] = 5
	read, err := ReadPayload(handle, 0, 4)
	if err != nil || !bytes.Equal(read, []byte{0, 0xff, 2, 3}) {
		t.Fatal(read, err)
	}
	if err = FreePayload(handle); err != nil {
		t.Fatal(err)
	}
	var fault *Error
	if err = FreePayload(handle); !errors.As(err, &fault) || fault.Status != StaleHandle {
		t.Fatal("повторное освобождение", err)
	}
}
