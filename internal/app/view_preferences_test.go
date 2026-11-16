package app

import (
	"encoding/binary"
	"math"
	"testing"
)

// TestViewPreferencesRoundTrip проверяет границы zoom/scroll и независимость режимов.
func TestViewPreferencesRoundTrip(t *testing.T) {
	for _, p := range []desktopViewPreferences{{}, {XOffset: math.MaxInt32, Zoom: 100, Columns: true, Follow: true, AutoScroll: true}, {Zoom: -100, AutoScroll: true, Language: 19}} {
		data, err := p.encode()
		if err != nil {
			t.Fatal(err)
		}
		restored, err := decodeViewPreferences(data[:])
		if err != nil || restored != p {
			t.Fatal(restored, err)
		}
	}
}

// TestViewPreferencesRejectUnknownData не разрешает молча принять новые поля/схему.
func TestViewPreferencesRejectUnknownData(t *testing.T) {
	good, _ := (desktopViewPreferences{}).encode()
	for _, offset := range []int{0, 4, 5, 6, 7, 20, 21, 22, 23} {
		damaged := good
		if offset == 4 {
			damaged[offset] = 8
		} else {
			damaged[offset] ^= 128
		}
		if _, err := decodeViewPreferences(damaged[:]); err == nil {
			t.Fatal("accepted unknown byte", offset)
		}
	}
	for _, p := range []desktopViewPreferences{{XOffset: math.MaxInt32 + 1}, {Zoom: 101}, {Zoom: -101}} {
		if _, err := p.encode(); err == nil {
			t.Fatal("accepted out of range", p)
		}
	}
	bad := good
	binary.LittleEndian.PutUint64(bad[8:16], math.MaxUint64)
	if _, err := decodeViewPreferences(bad[:]); err == nil {
		t.Fatal("overflow")
	}
	if _, err := decodeViewPreferences(good[:23]); err == nil {
		t.Fatal("truncated")
	}
}

// TestViewPreferencesAcceptPreviousSchema сохраняет чтение сеансов без выбора языка.
func TestViewPreferencesAcceptPreviousSchema(t *testing.T) {
	data, _ := (desktopViewPreferences{Columns: true}).encode()
	binary.LittleEndian.PutUint32(data[:4], 1)
	p, err := decodeViewPreferences(data[:])
	if err != nil || !p.Columns || p.Language != 0 {
		t.Fatal(p, err)
	}
}
