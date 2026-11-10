package document_test

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	doc "git.drblez.ru/drblez/uniedit/internal/document"
)

type diskBackend struct {
	file                *os.File
	failWrite, failSync bool
	writes, reads       int
	onSync              func()
}

func (b *diskBackend) Size(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s, err := b.file.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(s.Size()), nil
}
func (b *diskBackend) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b.reads++
	return b.file.ReadAt(p, off)
}
func (b *diskBackend) WriteAt(ctx context.Context, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b.writes++
	if b.failWrite {
		return 0, io.ErrShortWrite
	}
	return b.file.WriteAt(p, off)
}
func (b *diskBackend) Sync(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.failSync {
		return io.ErrClosedPipe
	}
	err := b.file.Sync()
	if b.onSync != nil {
		b.onSync()
	}
	return err
}
func testPageStore(t *testing.T) (*doc.PageStore, *diskBackend) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "pages")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	b := &diskBackend{file: f}
	s, err := doc.OpenPageStore(context.Background(), b, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	return s, b
}
func stream(pieces ...doc.Piece) doc.PieceStream {
	i := 0
	return doc.PieceStream{Count: uint64(len(pieces)), Next: func(context.Context) (doc.Piece, error) {
		if i >= len(pieces) {
			return doc.Piece{}, io.EOF
		}
		p := pieces[i]
		i++
		return p, nil
	}}
}
func piece(id uint64, length uint64) doc.Piece {
	return doc.Piece{StoreID: id, Generation: 1, StoreBytes: length, Length: length, Encoding: doc.UTF8, Kind: doc.BasePiece}
}
func rootFor(t *testing.T, store *doc.PageStore, pieces ...doc.Piece) *doc.Root {
	t.Helper()
	r, err := doc.CreateRoot(context.Background(), store, 1, doc.Format{Encoding: doc.UTF8, InsertionEOL: doc.LF}, stream(pieces...))
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func position(root *doc.Root, piece uint64, offset uint64) doc.DocPosition {
	return doc.DocPosition{RootID: root.ID(), PieceID: doc.PieceID(piece), Offset: offset}
}
func asciiBoundary(_ context.Context, p doc.Piece, offset uint64) error {
	if offset > p.Length {
		return doc.ErrInvalid
	}
	return nil
}
func content(t *testing.T, root *doc.Root, data map[uint64]string) string {
	t.Helper()
	var out strings.Builder
	err := root.Walk(context.Background(), func(p doc.Piece) error {
		value, ok := data[p.StoreID]
		if !ok || p.Start+p.Length > uint64(len(value)) {
			return doc.ErrInvalid
		}
		out.WriteString(value[p.Start : p.Start+p.Length])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestPersistentRootSplicePreservesOldPagesAndUnknownCounts(t *testing.T) {
	s, _ := testPageStore(t)
	before := rootFor(t, s, piece(1, 6), piece(2, 3))
	data := map[uint64]string{1: "abcdef", 2: "ghi", 3: "XYZ"}
	if before.Stats().UTF8Bytes.Known || before.Stats().LineBreaks.Known {
		t.Fatal("неизвестный агрегат превращён в ноль")
	}
	span := doc.DocRange{Start: position(before, 1, 2), End: position(before, 2, 1)}
	after, err := before.Splice(context.Background(), 2, span, stream(piece(3, 3)), before.Format(), asciiBoundary)
	if err != nil {
		t.Fatal(err)
	}
	if got := content(t, after, data); got != "abXYZhi" {
		t.Fatal(got)
	}
	if got := content(t, before, data); got != "abcdefghi" {
		t.Fatal("старый root изменён", got)
	}
	loaded, err := doc.LoadRoot(context.Background(), s, after.Reference())
	if err != nil || content(t, loaded, data) != "abXYZhi" {
		t.Fatal("root не восстановлен с диска", err)
	}
	if _, err = after.PieceAt(context.Background(), position(before, 1, 0)); !errors.Is(err, doc.ErrStale) {
		t.Fatal("старая позиция принята", err)
	}
}

func TestRootRejectsUnprovenCharacterBoundary(t *testing.T) {
	s, _ := testPageStore(t)
	root := rootFor(t, s, piece(1, 10))
	p := position(root, 1, 1)
	if _, err := root.Splice(context.Background(), 2, doc.DocRange{Start: p, End: p}, stream(), root.Format(), nil); !errors.Is(err, doc.ErrBoundaryUnproven) {
		t.Fatal("разрез символа без проверки принят", err)
	}
}

// TestUTF16OddPieceOnlyAtStoreEnd проверяет, что нечётный последний байт UTF-16
// допускается в куске только в конце хранилища.
func TestUTF16OddPieceOnlyAtStoreEnd(t *testing.T) {
	format := doc.Format{Encoding: doc.UTF16LE, BOM: true, InsertionEOL: doc.LF}
	for _, scenario := range []struct {
		name                      string
		start, length, storeBytes uint64
		valid                     bool
	}{
		{name: "tail", start: 2, length: 5, storeBytes: 7, valid: true},
		{name: "even", start: 2, length: 4, storeBytes: 7, valid: true},
		{name: "inside", start: 2, length: 3, storeBytes: 7},
		{name: "odd-start", start: 3, length: 4, storeBytes: 7},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s, _ := testPageStore(t)
			p := doc.Piece{StoreID: 1, Generation: 1, StoreBytes: scenario.storeBytes, Start: scenario.start, Length: scenario.length, Encoding: doc.UTF16LE, Kind: doc.BasePiece}
			root, err := doc.CreateRoot(context.Background(), s, 1, format, stream(p))
			if !scenario.valid {
				if !errors.Is(err, doc.ErrInvalid) {
					t.Fatal("кусок принят", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = doc.LoadRoot(context.Background(), s, root.Reference()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRootCancelledAndFailedPreparationCannotChangePublishedRoot(t *testing.T) {
	for _, failure := range []string{"cancel", "write", "sync"} {
		t.Run(failure, func(t *testing.T) {
			s, b := testPageStore(t)
			root := rootFor(t, s, piece(1, 6))
			ref := root.Reference()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch failure {
			case "cancel":
				cancel()
			case "write":
				b.failWrite = true
			case "sync":
				b.failSync = true
			}
			p := position(root, 1, 0)
			if _, err := root.Splice(ctx, 2, doc.DocRange{Start: p, End: p}, stream(piece(2, 1)), root.Format(), nil); err == nil {
				t.Fatal("ошибка подготовки потеряна")
			}
			if root.Reference() != ref {
				t.Fatal("опубликованный root изменён")
			}
			b.failWrite = false
			b.failSync = false
			if _, err := doc.LoadRoot(context.Background(), s, ref); err != nil {
				t.Fatal("последний root потерян", err)
			}
		})
	}
}

func TestRootLocalEditReadsLogarithmicPagesAndBoundsCache(t *testing.T) {
	s, b := testPageStore(t)
	const count = 16383
	i := uint64(0)
	input := doc.PieceStream{Count: count, Next: func(context.Context) (doc.Piece, error) { i++; return piece(i, 1), nil }}
	root, err := doc.CreateRoot(context.Background(), s, 1, doc.Format{Encoding: doc.UTF8, InsertionEOL: doc.LF}, input)
	if err != nil {
		t.Fatal(err)
	}
	oldReads, oldWrites := b.reads, b.writes
	p := position(root, count/2, 0)
	after, err := root.Splice(context.Background(), 2, doc.DocRange{Start: p, End: p}, stream(piece(count+1, 1)), root.Format(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if after.Stats().Pieces != count+1 || b.reads-oldReads > 512 || b.writes-oldWrites > 512 {
		t.Fatal("локальная правка прошла все pieces", after.Stats(), b.reads-oldReads, b.writes-oldWrites)
	}
	if s.Stats().CacheBytes > 16<<10 {
		t.Fatal("кэш вышел за бюджет", s.Stats())
	}
}

func TestEmptyRootAndCorruptPage(t *testing.T) {
	s, b := testPageStore(t)
	root := rootFor(t, s)
	p := position(root, 1, 0)
	filled, err := root.Splice(context.Background(), 2, doc.DocRange{Start: p, End: p}, stream(piece(1, 1)), root.Format(), nil)
	if err != nil || filled.Stats().Pieces != 1 {
		t.Fatal(filled, err)
	}
	ref := filled.Reference()
	offset := (int64(ref.ID)-1)*doc.PageBytes + 32
	if _, err = b.file.WriteAt([]byte{0xff}, offset); err != nil {
		t.Fatal(err)
	}
	fresh, err := doc.OpenPageStore(context.Background(), b, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = doc.LoadRoot(context.Background(), fresh, ref); !errors.Is(err, doc.ErrCorruptPage) {
		t.Fatal("повреждение не замечено", err)
	}
}

func TestLineCountsDoNotDoubleCountCRLFAcrossPieces(t *testing.T) {
	s, _ := testPageStore(t)
	a, b := piece(1, 1), piece(2, 1)
	a.LineBreaks = doc.Count{Known: true, Value: 1}
	b.LineBreaks = doc.Count{Known: true, Value: 1}
	root := rootFor(t, s, a, b)
	// Без сведений о краях pieces это могут быть CR и LF одного терминатора.
	if root.Stats().LineBreaks.Known {
		t.Fatal("сумма без доказанных границ объявлена точной", root.Stats())
	}
}

func TestPersistentAVLAgainstSmallFlatOracle(t *testing.T) {
	s, _ := testPageStore(t)
	root := rootFor(t, s)
	oracle := ""
	data := map[uint64]string{}
	rng := rand.New(rand.NewPCG(12, 34))
	for iteration := uint64(1); iteration <= 400; iteration++ {
		start := rng.IntN(len(oracle) + 1)
		end := start + rng.IntN(len(oracle)-start+1)
		locate := func(offset int) doc.DocPosition {
			if root.Stats().Pieces == 0 {
				return position(root, 1, 0)
			}
			var found doc.DocPosition
			index := uint64(0)
			if err := root.Walk(context.Background(), func(p doc.Piece) error {
				index++
				if found.RootID == 0 {
					if uint64(offset) <= p.Length {
						found = position(root, index, uint64(offset))
					} else {
						offset -= int(p.Length)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return found
		}
		span := doc.DocRange{Start: locate(start), End: locate(end)}
		insert := strings.Repeat(string(byte('a'+rng.IntN(26))), rng.IntN(8))
		data[iteration] = insert
		var input doc.PieceStream
		if insert != "" {
			input = stream(piece(iteration, uint64(len(insert))))
		}
		next, err := root.Splice(context.Background(), doc.Revision(iteration+1), span, input, root.Format(), asciiBoundary)
		if err != nil {
			t.Fatalf("правка %d: %v", iteration, err)
		}
		oracle = oracle[:start] + insert + oracle[end:]
		if got := content(t, next, data); got != oracle {
			t.Fatalf("правка %d: %q вместо %q", iteration, got, oracle)
		}
		root = next
	}
}
