package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// readAheadBackend измеряет реальные порции underlying reader и вводит short read.
type readAheadBackend struct {
	data           []byte
	calls, maxRead int
	short          bool
}

// ReadAt моделирует неизменяемый файл без скрытого RAM cache со стороны reader.
func (r *readAheadBackend) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.calls++
	r.maxRead = max(r.maxRead, len(data))
	if r.short && len(data) > 0 {
		data = data[:len(data)-1]
	}
	n := copy(data, r.data[offset:])
	if n < len(data) {
		return n, io.EOF
	}
	return n, nil
}

// TestSearchReadAheadCoordinatesAndFailures проверяет cache hit, смену позиции,
// чтение через границу, EOF, отмену и короткий read без подмены его успехом.
func TestSearchReadAheadCoordinatesAndFailures(t *testing.T) {
	raw := bytes.Repeat([]byte("я🙂\r\n"), 100000)
	backend := &readAheadBackend{data: raw}
	r := &searchReadAhead{reader: backend, size: uint64(len(raw))}
	for _, offset := range []int{0, 64 << 10, 128 << 10, 200 << 10, 0, len(raw) - 10} {
		data := make([]byte, 64<<10)
		n, err := r.ReadAt(t.Context(), data, int64(offset))
		want := min(len(data), len(raw)-offset)
		if n != want || !bytes.Equal(data[:n], raw[offset:offset+want]) || (err == nil) != (n == len(data)) {
			t.Fatal(offset, n, err)
		}
	}
	if backend.maxRead > 256<<10 || backend.calls >= 6 {
		t.Fatal(backend)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.ReadAt(ctx, make([]byte, 1), 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	backend.short = true
	r.data = nil
	if _, err := r.ReadAt(t.Context(), make([]byte, 1), 0); !errors.Is(err, source.ErrStaleSource) {
		t.Fatal(err)
	}
}
