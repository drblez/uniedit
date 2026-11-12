package source

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// TestObserveTailSkipsLargeBacklogWithoutLosingCarry проверяет metadata/readonly
// чтение последнего неполного scalar; t контролирует объём I/O независимо от часов.
func TestObserveTailSkipsLargeBacklogWithoutLosingCarry(t *testing.T) {
	input := newFollowInput()
	input.append([]byte("first\n"))
	f, err := NewFollowTail(t.Context(), input, followVersion(input.descriptor, 1), document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		t.Fatal(err)
	}
	input.append(append(bytes.Repeat([]byte("x"), 4<<20), 0xf0, 0x9f))
	before := input.reads
	update, err := f.ObserveTail(t.Context(), input)
	if err != nil || update.Kind != FollowAppend || update.Offset != input.descriptor.Size || update.PendingBytes != 2 {
		t.Fatal(update, err)
	}
	if input.maxRead > 64<<10 || input.reads-before > 2 {
		t.Fatal("backlog scanned", input.reads-before, input.maxRead)
	}
	input.append([]byte{0x99, 0x82, '\n'})
	update, err = f.ObserveTail(t.Context(), input)
	if err != nil || update.PendingBytes != 0 || update.Offset != input.descriptor.Size {
		t.Fatal(update, err)
	}
}

// followMemoryInput моделирует открытый descriptor и независимо меняющееся имя.
// clock задаёт mtime; ошибки/short read вводятся без реального ожидания ОС.
type followMemoryInput struct {
	data                            []byte
	descriptor, path                Metadata
	found                           bool
	clock                           int64
	descriptorErr, pathErr, readErr error
	short                           bool
	reads, maxRead                  int
}

// newFollowInput создаёт пустой regular source; следование ссылкам запрещено.
func newFollowInput() *followMemoryInput {
	m := Metadata{Identity: FileIdentity{System: "Linux", VolumeID: 1, FileLow: 2}, Regular: true, Volume: Btrfs, Permissions: Permissions{Readable: true}}
	return &followMemoryInput{descriptor: m, path: m, found: true}
}

// append добавляет raw bytes тому же объекту и переводит управляемые часы.
func (m *followMemoryInput) append(data []byte) {
	m.data = append(m.data, data...)
	m.clock++
	m.descriptor.Size = uint64(len(m.data))
	m.descriptor.Modified = Timestamp{Seconds: m.clock}
	m.path = m.descriptor
}

// Descriptor возвращает сведения старого открытого объекта, даже после rename.
func (m *followMemoryInput) Descriptor(ctx context.Context) (Metadata, error) {
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}
	return m.descriptor, m.descriptorErr
}

// Path отличает отсутствие имени от ошибки проверки metadata.
func (m *followMemoryInput) Path(ctx context.Context) (Metadata, bool, error) {
	if err := ctx.Err(); err != nil {
		return Metadata{}, false, err
	}
	return m.path, m.found, m.pathErr
}

// ReadAt сохраняет EOF/short-read semantics и считает bounded I/O порции.
func (m *followMemoryInput) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.reads++
	m.maxRead = max(m.maxRead, len(data))
	if m.readErr != nil {
		return 0, m.readErr
	}
	if offset < 0 || uint64(offset) > uint64(len(m.data)) {
		return 0, io.EOF
	}
	n := copy(data, m.data[offset:])
	if m.short && n > 0 {
		n--
	}
	if n < len(data) {
		return n, io.EOF
	}
	return n, nil
}

// followVersion связывает тестовый snapshot с заданным поколением.
func followVersion(m Metadata, generation uint64) SourceVersion {
	return SourceVersion{Generation: generation, Identity: m.Identity, Size: m.Size, Modified: m.Modified}
}

// TestFollowAppendRetainsUTF8AndCRCarry проверяет границы scalar/CRLF между Poll,
// отсутствие замены неполного символа и явное отключение с предупреждением.
func TestFollowAppendRetainsUTF8AndCRCarry(t *testing.T) {
	input := newFollowInput()
	f, err := NewFollow(followVersion(input.descriptor, 1), document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	emit := func(data []byte) error { _, err := text.Write(data); return err }
	for _, part := range [][]byte{{'A', 0xf0, 0x9f}, {0x99, 0x82, '\r'}, {'\n', 'B', '\n'}} {
		input.append(part)
		update, err := f.Poll(t.Context(), input, emit)
		if err != nil || update.Kind != FollowAppend || update.Current.Generation != 1 || update.Offset != uint64(len(input.data)) || !update.Enabled {
			t.Fatal(update, err)
		}
		if len(input.data) == 3 && (update.PendingBytes != 2 || text.String() != "A") {
			t.Fatal(update, text.String())
		}
		if len(input.data) == 6 && (!update.PendingCR || update.PendingBytes != 0) {
			t.Fatal(update)
		}
	}
	if text.String() != "A🙂\r\nB\n" || f.Snapshot().PendingLine {
		t.Fatal(text.String(), f.Snapshot())
	}
	input.append([]byte{0xe2, 0x82})
	if _, err = f.Poll(t.Context(), input, emit); err != nil {
		t.Fatal(err)
	}
	stopped := f.Stop()
	if stopped.Kind != FollowStopped || stopped.Enabled || stopped.PendingBytes != 2 {
		t.Fatal(stopped)
	}
	before := input.reads
	if update, err := f.Poll(t.Context(), input, emit); err != nil || update.Kind != FollowStopped || input.reads != before {
		t.Fatal(update, err)
	}
}

// TestFollowUTF16EveryByteBoundary проверяет BOM, odd byte и surrogate carry;
// продолжение выдаёт только полные UTF-8 scalar, а номера не требуют индекса.
func TestFollowUTF16EveryByteBoundary(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF16LE, document.UTF16BE} {
		input := newFollowInput()
		format := document.Format{Encoding: encoding, BOM: true, InsertionEOL: document.LF}
		f, err := NewFollow(followVersion(input.descriptor, 7), format)
		if err != nil {
			t.Fatal(err)
		}
		encoder, err := NewEncoder(encoding, true)
		if err != nil {
			t.Fatal(err)
		}
		var raw bytes.Buffer
		if err = encoder.Feed(t.Context(), []byte("A🙂\r\nя\n"), true, func(data []byte) error { _, err := raw.Write(data); return err }); err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		for _, b := range raw.Bytes() {
			input.append([]byte{b})
			update, err := f.Poll(t.Context(), input, func(data []byte) error {
				if !utf8.Valid(data) {
					t.Fatal("invalid UTF-8")
				}
				_, err := got.Write(data)
				return err
			})
			if err != nil || update.Current.Generation != 7 || update.PendingBytes > 3 {
				t.Fatal(encoding, update, err)
			}
		}
		if got.String() != "A🙂\r\nя\n" || f.Snapshot().PendingBytes != 0 || f.Snapshot().PendingLine {
			t.Fatal(encoding, got.String(), f.Snapshot())
		}
	}
}

// TestFollowShowsInvalidUnitsImmediately проверяет, что недопустимые байты
// выдаются сразу, а корректный незавершённый символ, старший суррогат и нечётный
// байт UTF-16 ждут дописывания.
func TestFollowShowsInvalidUnitsImmediately(t *testing.T) {
	for _, test := range []struct {
		format  document.Format
		parts   [][]byte
		emitted []string
		pending []uint8
	}{
		{
			document.Format{Encoding: document.UTF8, InsertionEOL: document.LF},
			[][]byte{{'A', 0xff}, {0xe2, 0x82}, {'B'}},
			[]string{"A\xff", "", "\xe2\x82B"},
			[]uint8{0, 2, 0},
		},
		{
			document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF},
			[][]byte{{0xff, 0xfe, 0, 0xd8}, {0x41, 0}, {0x42}, {0}, {0, 0xdc}},
			[]string{"", "\xed\xa0\x80A", "", "B", "\xed\xb0\x80"},
			[]uint8{2, 0, 1, 0, 0},
		},
	} {
		input := newFollowInput()
		f, err := NewFollow(followVersion(input.descriptor, 1), test.format)
		if err != nil {
			t.Fatal(err)
		}
		for i, part := range test.parts {
			input.append(part)
			var got []byte
			update, err := f.Poll(t.Context(), input, func(data []byte) error { got = append(got, data...); return nil })
			if err != nil || update.Kind != FollowAppend || string(got) != test.emitted[i] || update.PendingBytes != test.pending[i] {
				t.Fatalf("%s порция %d: %x, pending %d: %v", test.format.Encoding, i, got, update.PendingBytes, err)
			}
		}
	}
}

// TestFollowTruncateReplaceMissingAndReadFailure не смешивает поколения и не
// считает ошибку чтения исчезновением пути; Rebind обязателен до новых bytes.
func TestFollowTruncateReplaceMissingAndReadFailure(t *testing.T) {
	for _, kind := range []FollowEventKind{FollowTruncated, FollowReplaced, FollowMissing, FollowReadFailed} {
		t.Run(string(kind), func(t *testing.T) {
			input := newFollowInput()
			input.append([]byte("old123\n"))
			format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
			f, err := NewFollow(followVersion(input.descriptor, 4), format)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.Poll(t.Context(), input, func([]byte) error { return nil }); err != nil {
				t.Fatal(err)
			}
			before := f.Snapshot()
			input.reads = 0
			switch kind {
			case FollowTruncated:
				input.data = []byte("n\n")
				input.descriptor.Size = 2
				input.descriptor.Modified.Seconds++
				input.path = input.descriptor
			case FollowReplaced:
				input.path.Identity.FileLow++
				input.path.Size = 4
				input.path.Modified.Seconds++
			case FollowMissing:
				input.found = false
			case FollowReadFailed:
				input.pathErr = errors.New("read failure")
			}
			update, err := f.Poll(t.Context(), input, func([]byte) error { t.Fatal("mixed source versions"); return nil })
			if update.Kind != kind || update.Current != before.Current || update.Offset != before.Offset || input.reads != 0 {
				t.Fatal(update, err)
			}
			if kind == FollowReadFailed {
				if err == nil {
					t.Fatal("lost read error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == FollowMissing {
				if update.NeedsRebind {
					t.Fatal(update)
				}
				return
			}
			if !update.NeedsRebind || update.Next.Generation != 5 {
				t.Fatal(update)
			}
			input.descriptor = input.path
			input.data = []byte("n\n")
			input.descriptor.Size = 2
			input.path = input.descriptor
			next := update.Next
			next.Size = 2
			if err = f.Bind(next, format); err != nil {
				t.Fatal(err)
			}
			var got strings.Builder
			update, err = f.Poll(t.Context(), input, func(data []byte) error { _, err := got.Write(data); return err })
			if err != nil || update.Current.Generation != 5 || update.Offset != 2 || got.String() != "n\n" {
				t.Fatal(update, got.String(), err)
			}
		})
	}
}

// TestFollowBoundedReadsCancellationAndAtomicPoll проверяет отсутствие массива
// всего нового хвоста и повтор только последней незафиксированной порции.
func TestFollowBoundedReadsCancellationAndAtomicPoll(t *testing.T) {
	input := newFollowInput()
	f, err := NewFollow(followVersion(input.descriptor, 1), document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
	if err != nil {
		t.Fatal(err)
	}
	input.append([]byte(strings.Repeat("x", 200000)))
	stop := errors.New("emit failure")
	if _, err = f.Poll(t.Context(), input, func([]byte) error { return stop }); !errors.Is(err, stop) || f.Snapshot().Offset != 0 {
		t.Fatal(f.Snapshot(), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := input.reads
	if _, err = f.Poll(ctx, input, func([]byte) error { return nil }); !errors.Is(err, context.Canceled) || input.reads != before {
		t.Fatal(err)
	}
	count := 0
	for f.Snapshot().Offset < uint64(len(input.data)) {
		if _, err = f.Poll(t.Context(), input, func(data []byte) error { count += len(data); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if count != len(input.data) || input.maxRead > 64<<10 {
		t.Fatal(count, input.maxRead)
	}
	input.append([]byte("tail"))
	input.short = true
	beforeOffset := f.Snapshot().Offset
	if update, err := f.Poll(t.Context(), input, func([]byte) error { t.Fatal("short read emitted"); return nil }); err == nil || update.Kind != FollowReadFailed || f.Snapshot().Offset != beforeOffset {
		t.Fatal(update, err)
	}
}

// TestFollowTailBootstrapsWithoutPrefixPass переносит неполный scalar/CR у EOF,
// затем принимает append без повторного чтения старого большого файла.
func TestFollowTailBootstrapsWithoutPrefixPass(t *testing.T) {
	for _, text := range []string{"before\r", "before\n\xf0\x9f", "before\ncomplete"} {
		input := &followMemoryInput{data: []byte(text)}
		version := followVersion(sourceFollowMetadataForTail(uint64(len(text))), 1)
		input.descriptor = sourceFollowMetadataForTail(uint64(len(text)))
		input.path = input.descriptor
		input.found = true
		f, err := NewFollowTail(t.Context(), input, version, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF})
		if err != nil || f.Snapshot().Offset != uint64(len(text)) {
			t.Fatal(err)
		}
	}
}

// sourceFollowMetadataForTail задаёт проверяемый synthetic descriptor без I/O.
func sourceFollowMetadataForTail(size uint64) Metadata {
	return Metadata{Regular: true, Permissions: Permissions{Readable: true}, Identity: FileIdentity{System: "Linux", FileLow: 1}, Size: size}
}
