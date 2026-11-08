package source

import (
	"context"
	"errors"
	"io"
	"testing"
)

type countedReader struct {
	size    uint64
	calls   int
	maxRead int
	short   bool
}

func (r *countedReader) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.calls++
	r.maxRead = max(r.maxRead, len(p))
	n := len(p)
	if r.short {
		n /= 2
	}
	for i := 0; i < n; i++ {
		p[i] = byte((uint64(off) + uint64(i)) % 251)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func TestPagedReadNeedsOnlyRequestedPagesAndRespectsBudget(t *testing.T) {
	version := SourceVersion{Generation: 1, Identity: FileIdentity{System: "Linux", FileLow: 1}, Size: 64 << 30}
	backend := &countedReader{size: version.Size}
	reader, err := NewPagedReader(backend, version, PageConfig{PageBytes: 64 << 10, CacheBytes: 2 * (64<<10 + 256)})
	if err != nil {
		t.Fatal(err)
	}
	if backend.calls != 0 {
		t.Fatal("обязательный проход при открытии")
	}
	data := make([]byte, 100)
	offset := int64(63<<30) + 17
	if n, err := reader.ReadAt(context.Background(), data, offset); err != nil || n != len(data) {
		t.Fatal(n, err)
	}
	for i, b := range data {
		if b != byte((uint64(offset)+uint64(i))%251) {
			t.Fatal("координаты неверны")
		}
	}
	if _, err = reader.ReadAt(context.Background(), data, offset); err != nil || backend.calls != 1 {
		t.Fatal("повтор не использовал кэш", err, backend.calls)
	}
	for i := 0; i < 10; i++ {
		if _, err = reader.ReadAt(context.Background(), data, int64(i<<20)); err != nil {
			t.Fatal(err)
		}
	}
	if reader.Stats().Entries > 2 || reader.Stats().Bytes > 2*(64<<10+256) || backend.maxRead > 64<<10 {
		t.Fatal(reader.Stats(), backend.maxRead)
	}
}
func TestShortKnownSourceIsStaleAndCancelledReadDoesNotRun(t *testing.T) {
	backend := &countedReader{short: true}
	version := SourceVersion{Generation: 1, Identity: FileIdentity{System: "Linux", FileLow: 1}, Size: 100}
	reader, err := NewPagedReader(backend, version, PageConfig{PageBytes: 64, CacheBytes: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reader.ReadAt(context.Background(), make([]byte, 10), 0); !errors.Is(err, ErrStaleSource) {
		t.Fatal("короткий файл усечён успешно", err)
	}
	count := backend.calls
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = reader.ReadAt(ctx, make([]byte, 10), 0); !errors.Is(err, context.Canceled) || backend.calls != count {
		t.Fatal("I/O после отмены", err)
	}
}
