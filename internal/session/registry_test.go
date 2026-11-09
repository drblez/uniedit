package session

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

// TestRegistryRejectsUnknownAndPartialWithoutWriting проверяет последовательный
// выбор checkpoint, короткую запись/CRC/schema и запрет молчаливой починки файла.
func TestRegistryRejectsUnknownAndPartialWithoutWriting(t *testing.T) {
	ctx := context.Background()
	backend := &walBytes{}
	registry, err := OpenRegistry(ctx, backend, func(RegistryEntry) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i < 4; i++ {
		if err = registry.Append(ctx, RegistryEntry{DocumentID: 1, Generation: i, Checkpoint: 2, Closed: i == 3}); err != nil {
			t.Fatal(err)
		}
	}
	var seen []RegistryEntry
	if _, err = OpenRegistry(ctx, backend, func(e RegistryEntry) error { seen = append(seen, e); return nil }); err != nil || len(seen) != 3 || !seen[2].Closed {
		t.Fatal(seen, err)
	}
	for _, kind := range []string{"tail", "crc", "schema"} {
		damaged := append([]byte(nil), backend.data...)
		switch kind {
		case "tail":
			damaged = damaged[:len(damaged)-1]
		case "crc":
			damaged[80] ^= 1
		case "schema":
			damaged[4] = 2
		}
		b := &walBytes{data: damaged}
		before := append([]byte(nil), damaged...)
		if _, err = OpenRegistry(ctx, b, func(RegistryEntry) error { return nil }); err == nil || !bytes.Equal(before, b.data) {
			t.Fatal(kind, err)
		}
	}
	backend.short = true
	if err = registry.Append(ctx, RegistryEntry{DocumentID: 1, Generation: 4, Checkpoint: 2}); err == nil {
		t.Fatal("short")
	}
	if err = registry.Append(ctx, RegistryEntry{DocumentID: 1, Generation: 4, Checkpoint: 2}); err == nil {
		t.Fatal("retry")
	}
	if _, err = OpenRegistry(ctx, &walBytes{data: []byte("UERS")}, func(RegistryEntry) error { return nil }); !errors.Is(err, ErrManifestCorrupt) {
		t.Fatal(err)
	}
}
