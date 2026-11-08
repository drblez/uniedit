package document

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
)

// GraphVerifier имеет одного owner. Marks и очередь — отдельные пустые scratch
// files; каждый ID/checksum проверяется один раз за последовательный replay.
// Новые immutable pages можно добавлять в PageStore между Validate. RAM O(1),
// Обход O(уникальных pages/edges), плюс стоимость lookup stores; вся история
// не обходится заново на каждый Commit.
// Любая ошибка poison-ит verifier; прежний проверенный prefix остаётся у caller.
type GraphVerifier struct {
	pages                   *PageStore
	marks, queue            PageBackend
	read, written, verified uint64
	failed                  bool
}

func NewGraphVerifier(ctx context.Context, pages *PageStore, marks, queue PageBackend) (*GraphVerifier, error) {
	if ctx == nil || pages == nil || marks == nil || queue == nil {
		return nil, ErrInvalid
	}
	for _, backend := range []PageBackend{marks, queue} {
		size, err := backend.Size(ctx)
		if err != nil {
			return nil, err
		}
		if size != 0 {
			return nil, ErrInvalid
		}
	}
	return &GraphVerifier{pages: pages, marks: marks, queue: queue}, nil
}
func (v *GraphVerifier) VerifiedPages() uint64 { return v.verified }
func graphRecord(item RetainedPage) [48]byte {
	var out [48]byte
	binary.LittleEndian.PutUint64(out[:8], item.Ref.ID)
	out[8] = byte(item.Kind)
	copy(out[16:], item.Ref.Checksum[:])
	return out
}
func graphItem(data [48]byte) RetainedPage {
	ref := PageRef{ID: binary.LittleEndian.Uint64(data[:8])}
	copy(ref.Checksum[:], data[16:])
	return RetainedPage{Ref: ref, Kind: PageKind(data[8])}
}
func graphWrite(ctx context.Context, backend PageBackend, data []byte, offset uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := backend.WriteAt(ctx, data, int64(offset))
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}
func (v *GraphVerifier) push(ctx context.Context, item RetainedPage, highWater uint64) error {
	if !item.Kind.valid() || item.Ref.ID == 0 || item.Ref.ID > highWater || item.Ref.ID > math.MaxInt64/48 || item.Ref.Checksum == ([32]byte{}) {
		return ErrCorruptPage
	}
	offset := (item.Ref.ID - 1) * 48
	var previous [48]byte
	n, err := v.marks.ReadAt(ctx, previous[:], int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != 0 && n != len(previous) {
		return ErrCorruptPage
	}
	if previous != ([48]byte{}) {
		if previous != graphRecord(item) {
			return ErrCorruptPage
		}
		return nil
	}
	if v.written >= math.MaxInt64/48 {
		return ErrOverflow
	}
	record := graphRecord(item)
	if err = graphWrite(ctx, v.marks, record[:], offset); err != nil {
		return err
	}
	if err = graphWrite(ctx, v.queue, record[:], v.written*48); err != nil {
		return err
	}
	v.written++
	return nil
}
func (v *GraphVerifier) Validate(ctx context.Context, retained func(context.Context, func(RetainedPage) error) error, stores StoreSealResolver) (failure error) {
	if v == nil || ctx == nil || retained == nil || stores == nil {
		return ErrInvalid
	}
	if v.failed {
		return ErrStoreFailed
	}
	defer func() {
		if failure != nil {
			v.failed = true
		}
	}()
	highWater := v.pages.Stats().Pages
	seeds := uint64(0)
	if err := retained(ctx, func(item RetainedPage) error { seeds++; return v.push(ctx, item, highWater) }); err != nil {
		return err
	}
	if seeds == 0 {
		return ErrInvalid
	}
	for v.read < v.written {
		if err := ctx.Err(); err != nil {
			return err
		}
		var data [48]byte
		n, err := v.queue.ReadAt(ctx, data[:], int64(v.read*48))
		if err != nil {
			return err
		}
		if n != len(data) {
			return ErrCorruptPage
		}
		item := graphItem(data)
		if !catalogueZero(data[9:16]) || !item.Kind.valid() {
			return ErrCorruptPage
		}
		page, err := v.pages.readPage(ctx, item.Ref, byte(item.Kind))
		if err != nil {
			return err
		}
		err = v.pages.compactEdges(ctx, item.Ref, item.Kind, page, func(next RetainedPage) error {
			if next.Ref.ID == 0 {
				if next.Ref != (PageRef{}) {
					return ErrCorruptPage
				}
				return nil
			}
			if next.Ref.ID >= item.Ref.ID {
				return ErrCorruptPage
			}
			return v.push(ctx, next, highWater)
		}, stores)
		if err != nil {
			return err
		}
		v.read++
		v.verified++
	}
	return nil
}
