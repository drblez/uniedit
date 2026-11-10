//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// binarySample — файл с недопустимыми единицами и ожидаемая проекция его текста.
type binarySample struct {
	name       string
	raw        []byte
	format     document.Format
	projection string
}

// Образцы покрывают все виды недопустимых единиц §5.1: байты UTF-8, включая
// неполную последовательность в конце; неопределённый байт CP1251; одиночные
// суррогаты и нечётный последний байт UTF-16; одиночный байт FF; пустой файл.
var (
	binaryUTF8 = binarySample{
		name:       "utf8.bin",
		raw:        []byte{0x00, 0x01, 0x1b, 'E', 'R', 'R', 'O', 'R', 0xff, 0xe2, 0x82, '\n', 0x80, 0x80, 0xed, 0xa0, 0x80, 0xc0, 0xaf, 0x7f, 0xe2, 0x82, 0xac, '\r', '\n', 0xf0, 0x9f},
		format:     document.Format{Encoding: document.UTF8, InsertionEOL: document.LF},
		projection: "\x00\x01\x1bERROR\xff\xe2\x82\n\x80\x80\xed\xa0\x80\xc0\xaf\x7f\xe2\x82\xac\r\n\xf0\x9f",
	}
	binaryCP1251 = binarySample{
		name:       "cp1251.txt",
		raw:        []byte{'a', 0x98, 0xff, '\n', 0x98},
		format:     document.Format{Encoding: document.CP1251, InsertionEOL: document.LF},
		projection: "a\x98я\n\x98",
	}
	binaryUTF16LE = binarySample{
		name:       "utf16le.txt",
		raw:        []byte{0xff, 0xfe, 'a', 0, 0x00, 0xd8, 'b', 0, 0xff, 0xdf, 0x3d, 0xd8, 0x00, 0xde, '\n', 0, 0x00, 0xdc, 0x41},
		format:     document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF},
		projection: "a\xed\xa0\x80b\xed\xbf\xbf\xf0\x9f\x98\x80\n\xed\xb0\x80\xe0\x81\x81",
	}
	binaryFF = binarySample{
		name:       "ff.bin",
		raw:        []byte{0xff},
		format:     document.Format{Encoding: document.UTF8, InsertionEOL: document.LF},
		projection: "\xff",
	}
	binaryEmpty = binarySample{
		name:   "empty.bin",
		raw:    []byte{},
		format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF},
	}
)

// binaryFixture — реальный пул worker и каталог временных файлов теста.
type binaryFixture struct {
	ctx  context.Context
	pool *worker.Pool
	base string
}

// newBinaryFixture запускает пул; cleanup закрывает каталоги до Stop/Wait пула.
func newBinaryFixture(t *testing.T) *binaryFixture {
	t.Helper()
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен UNIEDIT_TEST_WORKER")
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &binaryFixture{ctx: worker.WithOperationID(parent, 1100), pool: pool, base: base}
}

// write создаёт файл образца и возвращает его путь.
func (f *binaryFixture) write(t *testing.T, sample binarySample) string {
	t.Helper()
	path := filepath.Join(f.base, sample.name)
	if err := os.WriteFile(path, sample.raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// editor строит защищённый Edit по файлу образца через реальный worker: база
// готовится session.PrepareBase внутри app.PrepareEditor из исходных байтов.
func (f *binaryFixture) editor(t *testing.T, sample binarySample) (*app.Editor, *worker.RemoteDirectory) {
	t.Helper()
	path := f.write(t, sample)
	resources := []worker.ResourceKey{{Generation: 1}}
	input, err := f.pool.OpenSource(f.ctx, worker.ViewportRole, path, resources)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := input.SourceMetadata(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := source.SourceVersion{Generation: 1, Identity: observed.Identity, Size: observed.Size, Modified: observed.Modified}
	directory, err := f.pool.OpenStateRoot(f.ctx, filepath.Join(f.base, "state-"+sample.name), resources)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := directory.Close(f.ctx); err != nil {
			t.Error(err)
		}
	})
	doc, err := document.NewDocument(document.DocumentOptions{ID: 1, RootID: 1, SourceID: 1, Mode: document.Browse, Format: sample.format, Recovery: document.NoRecovery})
	if err != nil {
		t.Fatal(err)
	}
	editor, err := app.PrepareEditor(f.ctx, doc, input, app.RemoteEditStorage{Directory: directory, Pool: f.pool}, app.EditorOptions{Generation: 1, SourcePath: path, Expected: expected})
	if err != nil {
		t.Fatal(err)
	}
	if err = input.Close(f.ctx); err != nil {
		t.Fatal(err)
	}
	return editor, directory
}

// serializeEditor сохраняет текущий root тем же путём, что Save: снимок root
// и RootSerializer в прежней кодировке документа.
func serializeEditor(t *testing.T, ctx context.Context, e *app.Editor) []byte {
	t.Helper()
	snapshot, err := document.FreezeRoot(ctx, e.Document, e.Root, e.History, &rootRetention{})
	if err != nil {
		t.Fatal(err)
	}
	codec, err := source.NewRootSerializer(e.Resolver())
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err = snapshot.Serialize(ctx, codec, func(data []byte) error { _, err := output.Write(data); return err }); err != nil {
		t.Fatal(err)
	}
	if err = snapshot.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

// editorProjection читает проекцию всего root.
func editorProjection(t *testing.T, ctx context.Context, e *app.Editor) string {
	t.Helper()
	whole, err := e.WholeRange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	if err = e.StreamUTF8(ctx, whole, func(data []byte) error { _, err := text.Write(data); return err }); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

// replaceStoredBytes заменяет диапазон stored offsets root (без BOM) текстом
// проекции text одной группой истории; пустой text удаляет диапазон.
func replaceStoredBytes(t *testing.T, ctx context.Context, e *app.Editor, start, end uint64, text string) {
	t.Helper()
	from, err := e.Root.PositionAtStoredOffset(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	to, err := e.Root.PositionAtStoredOffset(ctx, end)
	if err != nil {
		t.Fatal(err)
	}
	var stream func(func([]byte) error) error
	if text != "" {
		stream = func(emit func([]byte) error) error { return emit([]byte(text)) }
	}
	group, err := e.History.NextGroupID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Replace(ctx, e.Document.Snapshot().Revision, document.DocRange{Start: from, End: to}, group, stream); err != nil {
		t.Fatal(start, end, err)
	}
}

// concat собирает ожидаемые байты из частей.
func concat(parts ...[]byte) []byte {
	return bytes.Join(parts, nil)
}

// TestBinaryFilesOpenFirstScreen открывает двоичные файлы без явной кодировки:
// первый экран Browse показывает проекцию всех байтов, префиксы UTF-32 не
// отвергаются.
func TestBinaryFilesOpenFirstScreen(t *testing.T) {
	f := newBinaryFixture(t)
	index := app.NewOpenDocuments()
	inspector := worker.RemoteInspector{Pool: f.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}
	samples := []binarySample{
		binaryUTF8, binaryUTF16LE, binaryFF, binaryEmpty,
		{name: "utf32le-prefix.bin", raw: []byte{0xff, 0xfe, 0, 0, 'E', 0, 0, 0}, format: document.Format{Encoding: document.UTF16LE, BOM: true}, projection: "\x00E\x00"},
		{name: "utf32be-prefix.bin", raw: []byte{0, 0, 0xfe, 0xff}, format: document.Format{Encoding: document.UTF8}, projection: "\x00\x00\xfe\xff"},
	}
	for _, sample := range samples {
		t.Run(sample.name, func(t *testing.T) {
			decision, err := index.Begin(f.ctx, inspector, app.OpenRequest{Path: f.write(t, sample), ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			opened, err := app.ReadOpenedSource(f.ctx, f.pool, decision.Ticket, 256<<10)
			if err != nil {
				t.Fatal(err)
			}
			var shown []byte
			for _, fragment := range opened.Page.Fragments {
				shown = append(shown, fragment.Text...)
			}
			state := opened.Document.Snapshot()
			if string(shown) != sample.projection || state.Format.Encoding != sample.format.Encoding || state.Format.BOM != sample.format.BOM || state.Mode != document.Browse || opened.Page.More {
				t.Fatalf("%v %x", state, shown)
			}
			if err = decision.Ticket.Abort(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestBinaryFilesRoundTripWithoutEdits готовит базу Edit по файлу и сохраняет её
// без правок: результат побайтно совпадает с исходным файлом.
func TestBinaryFilesRoundTripWithoutEdits(t *testing.T) {
	f := newBinaryFixture(t)
	for _, sample := range []binarySample{binaryUTF8, binaryCP1251, binaryUTF16LE, binaryFF, binaryEmpty} {
		t.Run(sample.name, func(t *testing.T) {
			editor, _ := f.editor(t, sample)
			if got := editorProjection(t, f.ctx, editor); got != sample.projection {
				t.Fatalf("проекция %x", got)
			}
			if got := serializeEditor(t, f.ctx, editor); sha256.Sum256(got) != sha256.Sum256(sample.raw) {
				t.Fatalf("сохранено %x", got)
			}
		})
	}
}

// TestBinaryFilesEditsPreserveUntouchedBytes правит двоичный UTF-8 и UTF-16LE
// между недопустимыми единицами: неизменённые байты сохраняются побайтно, а
// Undo всех правок возвращает исходный файл.
func TestBinaryFilesEditsPreserveUntouchedBytes(t *testing.T) {
	f := newBinaryFixture(t)
	type edit struct {
		start, end uint64
		text       string
	}
	data := binaryUTF16LE.raw[2:]
	for _, scenario := range []struct {
		sample binarySample
		edits  []edit
		want   []byte
	}{
		{
			sample: binaryUTF8,
			edits:  []edit{{25, 25, "Ж"}, {12, 14, ""}, {3, 8, "Привет"}},
			want:   concat(binaryUTF8.raw[:3], []byte("Привет"), binaryUTF8.raw[8:12], binaryUTF8.raw[14:25], []byte("Ж"), binaryUTF8.raw[25:]),
		},
		{
			sample: binaryUTF16LE,
			edits:  []edit{{14, 16, ""}, {6, 8, ""}, {4, 4, "Ж"}},
			want:   concat(binaryUTF16LE.raw[:2], data[:4], []byte{0x16, 0x04}, data[4:6], data[8:14], data[16:]),
		},
	} {
		t.Run(scenario.sample.name, func(t *testing.T) {
			editor, _ := f.editor(t, scenario.sample)
			for _, change := range scenario.edits {
				replaceStoredBytes(t, f.ctx, editor, change.start, change.end, change.text)
			}
			if got := serializeEditor(t, f.ctx, editor); !bytes.Equal(got, scenario.want) {
				t.Fatalf("сохранено %x, ожидалось %x", got, scenario.want)
			}
			for range scenario.edits {
				if err := editor.StepHistory(f.ctx, editor.Document.Snapshot().Revision, false); err != nil {
					t.Fatal(err)
				}
			}
			if got := serializeEditor(t, f.ctx, editor); !bytes.Equal(got, scenario.sample.raw) {
				t.Fatalf("после Undo %x", got)
			}
		})
	}
}

// TestUTF16InvalidUnitsRewriteRestoresBytes перезаписывает весь root UTF-16
// через ReplaceAll: Encoder восстанавливает одиночные суррогаты и нечётный
// последний байт из проекции в исходные байты.
func TestUTF16InvalidUnitsRewriteRestoresBytes(t *testing.T) {
	f := newBinaryFixture(t)
	for _, scenario := range []struct {
		sample binarySample
		want   []byte
	}{
		{
			sample: binarySample{name: "rewrite-le.txt", raw: []byte{0xff, 0xfe, 'a', 0, 0x00, 0xd8, 'b', 0, 0xff, 0xdf, 'a', 0, 0x3d, 0xd8, 0x00, 0xde, 0x00, 0xdc, 'a', 0, 0x41}, format: document.Format{Encoding: document.UTF16LE, BOM: true, InsertionEOL: document.LF}},
			want:   []byte{0xff, 0xfe, 'c', 0, 0x00, 0xd8, 'b', 0, 0xff, 0xdf, 'c', 0, 0x3d, 0xd8, 0x00, 0xde, 0x00, 0xdc, 'c', 0, 0x41},
		},
		{
			sample: binarySample{name: "rewrite-be.txt", raw: []byte{0xfe, 0xff, 0, 'a', 0xd8, 0x00, 0, 'b', 0xdf, 0xff, 0, 'a', 0xd8, 0x3d, 0xde, 0x00, 0xdc, 0x00, 0, 'a', 0x41}, format: document.Format{Encoding: document.UTF16BE, BOM: true, InsertionEOL: document.LF}},
			want:   []byte{0xfe, 0xff, 0, 'c', 0xd8, 0x00, 0, 'b', 0xdf, 0xff, 0, 'c', 0xd8, 0x3d, 0xde, 0x00, 0xdc, 0x00, 0, 'c', 0x41},
		},
	} {
		t.Run(scenario.sample.name, func(t *testing.T) {
			editor, _ := f.editor(t, scenario.sample)
			group, err := editor.History.NextGroupID(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err = editor.ReplaceAll(f.ctx, editor.Document.Snapshot().Revision, search.Request{Pattern: "a", CaseSensitive: true}, "c", group); err != nil {
				t.Fatal(err)
			}
			if got := serializeEditor(t, f.ctx, editor); !bytes.Equal(got, scenario.want) {
				t.Fatalf("сохранено %x", got)
			}
			if err = editor.StepHistory(f.ctx, editor.Document.Snapshot().Revision, false); err != nil {
				t.Fatal(err)
			}
			if got := serializeEditor(t, f.ctx, editor); !bytes.Equal(got, scenario.sample.raw) {
				t.Fatalf("после Undo %x", got)
			}
		})
	}
}

// TestBinaryFilesRecoverWALOfBinaryDocument правит двоичный документ UTF-16LE,
// подтверждает WAL и восстанавливает root из metadata, WAL и raw stores:
// восстановленный root сохраняется теми же байтами, оборванный последний
// Commit оставляет состояние после первой правки.
func TestBinaryFilesRecoverWALOfBinaryDocument(t *testing.T) {
	f := newBinaryFixture(t)
	editor, directory := f.editor(t, binaryUTF16LE)
	baseline := editor.Catalogue.Reference()
	replaceStoredBytes(t, f.ctx, editor, 4, 4, "Ж")
	first := serializeEditor(t, f.ctx, editor)
	replaceStoredBytes(t, f.ctx, editor, 8, 10, "")
	second := serializeEditor(t, f.ctx, editor)
	if err := editor.Log.Sync(f.ctx); err != nil {
		t.Fatal(err)
	}
	object := func(name platform.ObjectName) *worker.Object {
		t.Helper()
		value, err := directory.Object(name, false)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	created := func(name platform.ObjectName) *worker.Object {
		t.Helper()
		value, err := directory.CreateObject(f.ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	wal := object(platform.ObjectName{Kind: platform.WALObject, ID: 1, Generation: 1})
	size, err := wal.Size(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	all := make([]byte, size)
	if _, err = wal.ReadAt(f.ctx, all, 0); err != nil {
		t.Fatal(err)
	}
	torn := newEditorPages(t)
	if _, err = torn.file.WriteAt(all[:size-1], 0); err != nil {
		t.Fatal(err)
	}
	storage := app.RemoteEditStorage{Directory: directory, Pool: f.pool}
	for generation, scenario := range []struct {
		name     string
		wal      document.PageBackend
		sequence uint64
		want     []byte
	}{
		{"complete", wal, 3, second},
		{"torn-commit", torn, 2, first},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			next := uint64(generation + 2)
			input := session.RecoveryInput{
				DocumentID: 1, Generation: 1,
				Metadata:  object(platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: 1}),
				WAL:       scenario.wal,
				Draft:     created(platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: next}),
				Marks:     created(platform.ObjectName{Kind: platform.TemporaryObject, ID: 1, Generation: next}),
				Queue:     created(platform.ObjectName{Kind: platform.TemporaryObject, ID: 2, Generation: next}),
				Catalogue: baseline, Open: storage.OpenStore,
				Owner: recoveryOwner(func(ctx context.Context) error { return ctx.Err() }),
			}
			recovered, err := session.RecoverRootHistory(f.ctx, input)
			if recovered == nil || scenario.name == "complete" && err != nil || scenario.name != "complete" && !errors.Is(err, session.ErrWALTruncated) || recovered.Replay.Last.Sequence != scenario.sequence {
				t.Fatal(recovered, err)
			}
			codec, err := source.NewRootSerializer(session.CatalogueResolver{Pages: recovered.Pages, Catalogue: recovered.Catalogue, Open: storage.OpenStore})
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if err = recovered.Root.Serialize(f.ctx, codec, func(data []byte) error { _, err := output.Write(data); return err }); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(output.Bytes(), scenario.want) {
				t.Fatalf("восстановлено %x, ожидалось %x", output.Bytes(), scenario.want)
			}
		})
	}
}
