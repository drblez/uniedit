package source

import (
	"errors"
	"testing"
)

func TestUTF8ValidatorAllChunkBoundariesAndMalformedInput(t *testing.T) {
	for _, text := range []string{"", "ASCII\r\n", "Привет🙂 café\x00", "𐀀\ufffd\U0010ffff"} {
		for cut := 0; cut <= len(text); cut++ {
			var validator UTF8Validator
			if err := validator.Feed([]byte(text[:cut]), false); err != nil {
				t.Fatal(cut, err)
			}
			if err := validator.Feed([]byte(text[cut:]), true); err != nil {
				t.Fatal(cut, err)
			}
		}
	}
	for _, data := range [][]byte{{0xff}, {0xc0, 0x80}, {0xed, 0xa0, 0x80}, {0xf4, 0x90, 0x80, 0x80}, {0x80, 0x80}, {0xf0, 0x9f, 0x99}, {0xe2, 'a'}, {'a', 0xf0, 0x9f, 0x99}} {
		for cut := 0; cut <= len(data); cut++ {
			var validator UTF8Validator
			err := validator.Feed(data[:cut], false)
			if err == nil {
				err = validator.Feed(data[cut:], true)
			}
			if !errors.Is(err, ErrInvalidEncoding) {
				t.Fatal(data, cut, err)
			}
			if err = validator.Feed([]byte("valid"), true); !errors.Is(err, ErrInvalidEncoding) {
				t.Fatal("failed validator resumed", err)
			}
		}
	}
}
