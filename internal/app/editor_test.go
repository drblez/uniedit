package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// editTestFile — малый oracle теста доменной логики; production использует worker.Object.
type editTestFile struct {
	data    []byte
	fail    bool
	onWrite func()
}

func (f *editTestFile) Size(ctx context.Context) (uint64, error) {
	return uint64(len(f.data)), ctx.Err()
}
func (f *editTestFile) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return bytes.NewReader(f.data).ReadAt(p, offset)
}
func (f *editTestFile) WriteAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.fail {
		return 0, io.ErrShortWrite
	}
	end := int(offset) + len(p)
	if end > len(f.data) {
		f.data = append(f.data, make([]byte, end-len(f.data))...)
	}
	copy(f.data[offset:], p)
	if f.onWrite != nil {
		f.onWrite()
	}
	return len(p), nil
}
func (f *editTestFile) Sync(ctx context.Context) error {
	if f.fail {
		return io.ErrClosedPipe
	}
	return ctx.Err()
}
func (f *editTestFile) Close(ctx context.Context) error { return ctx.Err() }

// editTestStorage индексирует только ограниченные синтетические тестовые объекты.
type editTestStorage struct {
	files     map[platform.ObjectName]*editTestFile
	failAdd   bool
	cancelAdd context.CancelFunc
}

func (s *editTestStorage) Create(ctx context.Context, n platform.ObjectName) (document.PageBackend, error) {
	if s.files[n] != nil {
		return nil, document.ErrInvalid
	}
	f := &editTestFile{}
	if n.Kind == platform.AddObject {
		f.fail = s.failAdd
		f.onWrite = s.cancelAdd
	}
	s.files[n] = f
	return f, ctx.Err()
}
func (s *editTestStorage) OpenStore(ctx context.Context, d document.StoreDescriptor) (session.StoreFile, error) {
	kind := platform.AddObject
	if d.Kind == document.BasePiece {
		kind = platform.BaseObject
	}
	f := s.files[platform.ObjectName{Kind: kind, ID: d.ID, Generation: d.Generation}]
	if f == nil {
		return nil, document.ErrInvalid
	}
	return f, ctx.Err()
}
func (s *editTestStorage) SyncNames(ctx context.Context) error { return ctx.Err() }
func (s *editTestStorage) Wait(ctx context.Context) error      { return ctx.Err() }

// editTestInput моделирует неизменяемый проверяемый исходник.
type editTestInput struct {
	editTestFile
	metadata source.Metadata
}

func (i *editTestInput) SourceMetadata(ctx context.Context) (source.Metadata, error) {
	return i.metadata, ctx.Err()
}

// testEditor подготавливает реальный root/history/WAL поверх тестового backend.
func testEditor(t *testing.T, encoding document.Encoding, text string) (*Editor, *editTestStorage) {
	t.Helper()
	ctx := context.Background()
	format := document.Format{Encoding: encoding, InsertionEOL: document.CRLF, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE}
	encoder, err := source.NewEncoder(encoding, format.BOM)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	for offset := 0; offset < len(text); {
		end := min(offset+64<<10, len(text))
		if err = encoder.Feed(ctx, []byte(text[offset:end]), end == len(text), func(data []byte) error { _, err := raw.Write(data); return err }); err != nil {
			t.Fatal(err)
		}
		offset = end
	}
	digest := sha256.Sum256(raw.Bytes())
	input := &editTestInput{editTestFile: editTestFile{data: raw.Bytes()}, metadata: source.Metadata{Regular: true, Identity: source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 2}, Size: uint64(raw.Len()), Volume: source.Btrfs, Permissions: source.Permissions{Readable: true, Writable: true}, HasFullHash: true, FullHash: digest}}
	version := source.SourceVersion{Generation: 1, Identity: input.metadata.Identity, Size: input.metadata.Size, HasFullHash: true, FullHash: digest}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: 1, SourceID: 1, Mode: document.Browse, Format: format, Recovery: document.NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	storage := &editTestStorage{files: map[platform.ObjectName]*editTestFile{}}
	editor, err := PrepareEditor(ctx, doc, input, storage, EditorOptions{Generation: 1, SourcePath: "/synthetic", Expected: version})
	if err != nil {
		t.Fatal(err)
	}
	return editor, storage
}

// editorText читает oracle небольшого теста; production никогда не материализует root.
func editorText(t *testing.T, e *Editor) string {
	t.Helper()
	ctx := context.Background()
	span, err := e.WholeRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	if err = e.StreamUTF8(ctx, span, func(data []byte) error { _, err := text.Write(data); return err }); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

// TestFindAndReplacePreserveUnchangedEOLAndSingleHistory охватывает все кодировки,
// Unicode chunk boundaries, перекрытия, revision, undo/redo и точный mixed EOL.
func TestFindAndReplacePreserveUnchangedEOLAndSingleHistory(t *testing.T) {
	for _, enc := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		t.Run(string(enc), func(t *testing.T) {
			original := strings.Repeat("ababa\r\nx\ry\n", 6000)
			e, _ := testEditor(t, enc, original)
			ctx := context.Background()
			before := e.Document.Snapshot()
			span, found, err := e.FindNext(ctx, search.Request{Pattern: "aba", From: 3})
			if err != nil || !found {
				t.Fatal(span, found, err)
			}
			expected, err := e.MapUTF8Range(ctx, 11, 14)
			if err != nil || span != expected {
				t.Fatal(span, expected, err)
			}
			if err = e.ReplaceAll(ctx, before.Revision, search.Request{Pattern: "aba", CaseSensitive: true}, "Z\n", 9); err != nil {
				t.Fatal(err)
			}
			want := strings.ReplaceAll(original, "aba", "Z\r\n")
			if got := editorText(t, e); got != want {
				t.Fatal("replace отличается", len(got), len(want))
			}
			if e.Document.Snapshot().Revision != before.Revision+1 {
				t.Fatal("больше одного Commit")
			}
			if err = e.StepHistory(ctx, e.Document.Snapshot().Revision, false); err != nil {
				t.Fatal(err)
			}
			if got := editorText(t, e); got != original {
				t.Fatal("undo")
			}
			if err = e.StepHistory(ctx, e.Document.Snapshot().Revision, true); err != nil {
				t.Fatal(err)
			}
			if got := editorText(t, e); got != want {
				t.Fatal("redo")
			}
		})
	}
}

// TestReplacementFailureAndCancelKeepAuthoritativeRoot доказывает отказ до Commit.
func TestReplacementFailureAndCancelKeepAuthoritativeRoot(t *testing.T) {
	for _, kind := range []string{"disk", "cancel", "stale", "absent"} {
		t.Run(kind, func(t *testing.T) {
			e, storage := testEditor(t, document.UTF8, strings.Repeat("🙂word\n", 10000))
			before, history := e.Document.Snapshot(), e.History.Reference()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			revision := before.Revision
			pattern := "word"
			switch kind {
			case "disk":
				storage.failAdd = true
			case "cancel":
				storage.cancelAdd = cancel
			case "stale":
				revision--
			case "absent":
				pattern = "absent"
			}
			err := e.ReplaceAll(ctx, revision, search.Request{Pattern: pattern}, "new", 1)
			if kind != "absent" && err == nil {
				t.Fatal("ожидался отказ")
			}
			if kind == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if e.Document.Snapshot() != before || e.History.Reference() != history {
				t.Fatal("частичный Commit")
			}
		})
	}
}
