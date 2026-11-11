package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// rootRaw читает raw-байты малого root теста без BOM.
func rootRaw(t *testing.T, e *Editor) []byte {
	t.Helper()
	data := make([]byte, e.Root.Stats().StoredBytes)
	if len(data) == 0 {
		return data
	}
	if _, err := (source.RootRawReader{Root: e.Root, Resolver: e.Resolver()}).ReadAt(t.Context(), data, 0); err != nil {
		t.Fatal(err)
	}
	return data
}

// storedRange переводит stored offsets текущего root в DocRange.
func storedRange(t *testing.T, e *Editor, start, end uint64) document.DocRange {
	t.Helper()
	a, err := e.Root.PositionAtStoredOffset(t.Context(), start)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Root.PositionAtStoredOffset(t.Context(), end)
	if err != nil {
		t.Fatal(err)
	}
	return document.DocRange{Start: a, End: b}
}

// replaceStored заменяет диапазон stored offsets текстом проекции text.
func replaceStored(t *testing.T, e *Editor, start, end uint64, text string) error {
	t.Helper()
	var stream func(func([]byte) error) error
	if text != "" {
		stream = func(emit func([]byte) error) error { return emit([]byte(text)) }
	}
	group, err := e.History.NextGroupID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return e.Replace(t.Context(), e.Document.Snapshot().Revision, storedRange(t, e, start, end), group, stream)
}

// storedOffset возвращает stored offset позиции текущего root.
func storedOffset(t *testing.T, e *Editor, position document.DocPosition) uint64 {
	t.Helper()
	offset, err := e.Root.StoredOffsetOf(t.Context(), position)
	if err != nil {
		t.Fatal(err)
	}
	return offset
}

func TestProbeSourceFormatOpensUTF32Prefixes(t *testing.T) {
	for _, scenario := range []struct {
		prefix   []byte
		encoding document.Encoding
		bom      uint64
	}{
		{prefix: []byte{0xff, 0xfe, 0, 0}, encoding: document.UTF16LE, bom: 2},
		{prefix: []byte{0, 0, 0xfe, 0xff}, encoding: document.UTF8},
	} {
		format, bom, err := probeSourceFormat(scenario.prefix)
		if err != nil || format.Encoding != scenario.encoding || bom != scenario.bom || format.BOM != (bom != 0) {
			t.Fatal(scenario.prefix, format, bom, err)
		}
	}
}

// TestPrepareEditorAcceptsIncompleteEnd строит Edit по файлу, конец которого —
// незавершённая единица: она попадает в root недопустимыми байтами проекции.
func TestPrepareEditorAcceptsIncompleteEnd(t *testing.T) {
	for _, scenario := range []struct {
		encoding   document.Encoding
		projection string
		raw        []byte
	}{
		{encoding: document.UTF8, projection: "abc\xe2\x82", raw: []byte("abc\xe2\x82")},
		{encoding: document.UTF16LE, projection: "ab\xe0\x81\x81", raw: []byte{'a', 0, 'b', 0, 0x41}},
		{encoding: document.UTF16BE, projection: "ab\xed\xa0\x80", raw: []byte{0, 'a', 0, 'b', 0xd8, 0}},
	} {
		t.Run(string(scenario.encoding), func(t *testing.T) {
			e, _ := testEditor(t, scenario.encoding, scenario.projection)
			if got := rootRaw(t, e); !bytes.Equal(got, scenario.raw) {
				t.Fatalf("raw %x", got)
			}
			if got := editorText(t, e); got != scenario.projection {
				t.Fatalf("проекция %x", got)
			}
			if count := e.Root.Stats().UTF8Bytes; !count.Known || count.Value != uint64(len(scenario.projection)) {
				t.Fatal(count)
			}
		})
	}
}

// TestCaptureSnapsInsideUTF16Triple привязывает native-позиции внутри тройки:
// каретку и viewport — к началу, концы выделения — наружу без принятия serial.
func TestCaptureSnapsInsideUTF16Triple(t *testing.T) {
	e, _ := testEditor(t, document.UTF16LE, "a\xed\xa0\x80b")
	o := &desktopOwner{}
	r := &desktopRecord{editor: e, full: true}
	if err := o.capture(t.Context(), r, &qt.ViewSnapshot{Anchor: 2, Caret: 2, Viewport: 3, Serial: 5}); err != nil {
		t.Fatal(err)
	}
	state := e.View.Snapshot()
	if storedOffset(t, e, state.Cursor) != 2 || storedOffset(t, e, state.Viewport) != 2 || state.Selection.Active {
		t.Fatal(state)
	}
	if err := o.capture(t.Context(), r, &qt.ViewSnapshot{Anchor: 3, Caret: 2, Serial: 6}); err != nil {
		t.Fatal(err)
	}
	state = e.View.Snapshot()
	if !state.Selection.Active || storedOffset(t, e, state.Selection.Range.Start) != 2 || storedOffset(t, e, state.Selection.Range.End) != 4 || storedOffset(t, e, state.Cursor) != 2 {
		t.Fatal(state)
	}
	if r.serial != 0 {
		t.Fatal("serial привязанного выделения принят", r.serial)
	}
	if err := o.capture(t.Context(), r, &qt.ViewSnapshot{Anchor: 1, Caret: 4, Serial: 7}); err != nil {
		t.Fatal(err)
	}
	if r.serial != 7 {
		t.Fatal("serial выделения на границах не принят", r.serial)
	}
}

// TestEditInsideUTF16TripleCoversWholeUnit расширяет правку, конец которой внутри
// тройки, до целой единицы, в том числе при выделении, привязанном capture наружу.
func TestEditInsideUTF16TripleCoversWholeUnit(t *testing.T) {
	e, _ := testEditor(t, document.UTF16LE, "a\xed\xa0\x80b")
	r := &desktopRecord{editor: e, full: true, handle: 7, generation: 1, revision: uint64(e.Document.Snapshot().Revision)}
	o := &desktopOwner{records: map[document.DocumentID]*desktopRecord{e.Document.Snapshot().ID: r}}
	// begin возвращает stored-границы принятой правки и признак расширения.
	begin := func(start, end, request uint64) (uint64, uint64, bool) {
		t.Helper()
		r.edit = nil
		frame := &qt.EditFrame{Event: qt.Event{Kind: qt.EditBeginEvent, RequestID: request, Arg0: r.seq + 1, Arg1: uint64(document.KeyboardEdit)}, Start: start, End: end}
		if _, err := o.editFrame(t.Context(), desktopJob{document: uint64(e.Document.Snapshot().ID), view: 7, revision: r.revision, generation: 1, frame: frame}); err != nil {
			t.Fatal(err)
		}
		if r.edit.failure != nil {
			t.Fatal(start, end, r.edit.failure)
		}
		span := r.edit.proposal.span
		if err := r.edit.proposal.Abort(); err != nil {
			t.Fatal(err)
		}
		return storedOffset(t, e, span.Start), storedOffset(t, e, span.End), r.edit.widened
	}
	for _, c := range []struct{ start, end, from, to uint64 }{{2, 2, 2, 4}, {3, 3, 2, 4}, {2, 4, 2, 4}, {1, 2, 2, 4}, {0, 3, 0, 4}} {
		if from, to, widened := begin(c.start, c.end, 0); from != c.from || to != c.to || !widened {
			t.Fatal(c, from, to, widened)
		}
	}
	for _, c := range []struct{ start, end, from, to uint64 }{{1, 4, 2, 4}, {1, 1, 2, 2}, {4, 5, 4, 6}} {
		if from, to, widened := begin(c.start, c.end, 0); from != c.from || to != c.to || widened {
			t.Fatal(c, from, to, widened)
		}
	}
	if err := o.capture(t.Context(), r, &qt.ViewSnapshot{Anchor: 2, Caret: 3, Serial: 9}); err != nil {
		t.Fatal(err)
	}
	if from, to, widened := begin(2, 3, 9); from != 2 || to != 4 || !widened {
		t.Fatal(from, to, widened)
	}
}

// TestUTF16OddTailOnlyAtDocumentEnd проверяет правило нечётного байта UTF-16:
// нечётное add-хранилище должно заканчивать документ, а вставка после
// нечётного конца выполняется перед ним.
func TestUTF16OddTailOnlyAtDocumentEnd(t *testing.T) {
	e, _ := testEditor(t, document.UTF16LE, "ab\xe0\x81\x81")
	if err := replaceStored(t, e, 5, 5, "x"); err != nil {
		t.Fatal("вставка после нечётного байта", err)
	}
	if got := rootRaw(t, e); !bytes.Equal(got, []byte{'a', 0, 'b', 0, 'x', 0, 0x41}) {
		t.Fatalf("%x", got)
	}
	if err := replaceStored(t, e, 0, 0, "x"); err != nil {
		t.Fatal(err)
	}
	if got := rootRaw(t, e); !bytes.Equal(got, []byte{'x', 0, 'a', 0, 'b', 0, 'x', 0, 0x41}) {
		t.Fatalf("%x", got)
	}
	if err := replaceStored(t, e, 8, 9, ""); err != nil {
		t.Fatal(err)
	}
	if err := replaceStored(t, e, 8, 8, "y"); err != nil {
		t.Fatal(err)
	}
	if got := rootRaw(t, e); !bytes.Equal(got, []byte{'x', 0, 'a', 0, 'b', 0, 'x', 0, 'y', 0}) {
		t.Fatalf("%x", got)
	}

	e, _ = testEditor(t, document.UTF16BE, "ab")
	revision := e.Document.Snapshot().Revision
	if err := replaceStored(t, e, 0, 2, "\xe0\x81\x81"); !errors.Is(err, errUTF16Tail) || e.Document.Snapshot().Revision != revision {
		t.Fatal("нечётный байт не в конце", err)
	}
	if err := replaceStored(t, e, 2, 4, "\xe0\x81\x81"); err != nil {
		t.Fatal(err)
	}
	if got := rootRaw(t, e); !bytes.Equal(got, []byte{0, 'a', 0x41}) {
		t.Fatalf("%x", got)
	}
	if err := replaceStored(t, e, 3, 3, "z"); err != nil {
		t.Fatal("вставка после нечётного add-хранилища", err)
	}
	if got := rootRaw(t, e); !bytes.Equal(got, []byte{0, 'a', 0, 'z', 0x41}) {
		t.Fatalf("%x", got)
	}
	if got := desktopNotice(errUTF16Tail); got != "Неполная единица UTF-16 может находиться только в конце документа." {
		t.Fatal(got)
	}
}

// TestDeletionSeamInsideUnit сводит части корректной единицы в соседние куски:
// E2|82 AC в UTF-8 и D800|DFFF в UTF-16. Каретка отступает с такого стыка, а
// поиск по root переводит координаты за ним.
func TestDeletionSeamInsideUnit(t *testing.T) {
	for _, scenario := range []struct {
		name               string
		encoding           document.Encoding
		projection, after  string
		start, end, target uint64
		seam               bool
		caret              uint64
	}{
		{name: "utf8", encoding: document.UTF8, projection: "\xe2X\x82\xacy", after: "\xe2\x82\xacy", start: 1, end: 2, target: 3, seam: true},
		{name: "utf16le", encoding: document.UTF16LE, projection: "\xed\xa0\x80X\xed\xbf\xbfy", after: "\xed\xa0\x80\xed\xbf\xbfy", start: 2, end: 4, target: 4, seam: true},
		{name: "utf16be", encoding: document.UTF16BE, projection: "\xed\xa0\x80X\xed\xbf\xbfy", after: "\xed\xa0\x80\xed\xbf\xbfy", start: 2, end: 4, target: 4, seam: true},
		{name: "utf8-plain", encoding: document.UTF8, projection: "aXby", after: "aby", start: 1, end: 2, target: 2, caret: 1},
		{name: "utf16-reverse", encoding: document.UTF16LE, projection: "\xed\xbf\xbfX\xed\xa0\x80y", after: "\xed\xbf\xbf\xed\xa0\x80y", start: 2, end: 4, target: 4, caret: 2},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			e, _ := testEditor(t, scenario.encoding, scenario.projection)
			if err := replaceStored(t, e, scenario.start, scenario.end, ""); err != nil {
				t.Fatal(err)
			}
			if got := editorText(t, e); got != scenario.after {
				t.Fatalf("%x", got)
			}
			seam, err := e.seamInside(t.Context(), scenario.start)
			if err != nil || seam != scenario.seam {
				t.Fatal(seam, err)
			}
			if got := storedOffset(t, e, e.View.Snapshot().Cursor); got != scenario.caret {
				t.Fatal("каретка", got)
			}
			state := e.Document.Snapshot()
			input, err := search.NewRootInput(search.SearchVersion{DocumentID: state.ID, RootID: state.RootID, Revision: state.Revision}, e.Root, e.Resolver(), &editTestFile{})
			if err != nil {
				t.Fatal(err)
			}
			matcher, err := search.NewMatcher(t.Context(), search.SearchRequest{Pattern: "y", CaseSensitive: true}, replacementTestAdmission)
			if err != nil {
				t.Fatal(err)
			}
			defer matcher.Close()
			found, ok, err := search.FindNextInput(t.Context(), input, func(ctx context.Context, line search.PreparedLine, emit func(search.Match) error) error {
				return matcher.ScanStream(ctx, func(send func([]byte) error) error { return line.Stream(ctx, send) }, emit)
			}, 0, false)
			if err != nil || !ok || found.Match.RawStart != scenario.target {
				t.Fatal(found, ok, err)
			}
		})
	}
}

// TestReplaceAllRestoresInvalidBytes проверяет, что перезапись всего root
// восстанавливает недопустимые единицы в исходные байты.
func TestReplaceAllRestoresInvalidBytes(t *testing.T) {
	for _, scenario := range []struct {
		encoding    document.Encoding
		projection  string
		before, raw []byte
	}{
		{encoding: document.UTF8, projection: "a\xff\xe2\x82ba", before: []byte("a\xff\xe2\x82ba"), raw: []byte("c\xff\xe2\x82bc")},
		{encoding: document.CP1251, projection: "a\x98я", before: []byte{'a', 0x98, 0xff}, raw: []byte{'c', 0x98, 0xff}},
		{encoding: document.UTF16LE, projection: "a\xed\xa0\x80b\xe0\x81\x81", before: []byte{'a', 0, 0, 0xd8, 'b', 0, 0x41}, raw: []byte{'c', 0, 0, 0xd8, 'b', 0, 0x41}},
		{encoding: document.UTF16BE, projection: "a\xed\xbf\xbfb\xe0\x81\x81", before: []byte{0, 'a', 0xdf, 0xff, 0, 'b', 0x41}, raw: []byte{0, 'c', 0xdf, 0xff, 0, 'b', 0x41}},
	} {
		t.Run(string(scenario.encoding), func(t *testing.T) {
			e, _ := testEditor(t, scenario.encoding, scenario.projection)
			if got := rootRaw(t, e); !bytes.Equal(got, scenario.before) {
				t.Fatalf("исходные байты %x", got)
			}
			if err := e.ReplaceAll(t.Context(), e.Document.Snapshot().Revision, search.Request{Pattern: "a", CaseSensitive: true}, "c", 1); err != nil {
				t.Fatal(err)
			}
			if got := rootRaw(t, e); !bytes.Equal(got, scenario.raw) {
				t.Fatalf("%x", got)
			}
		})
	}
}

// TestReplaceAllPendingIsBounded заменяет символ после серии байтов продолжения:
// разрез pending не уходит к началу серии, поэтому память не растёт с размером
// документа квадратично.
func TestReplaceAllPendingIsBounded(t *testing.T) {
	const size = 4 << 20
	e, _ := testEditor(t, document.UTF8, strings.Repeat("\x80", size)+"a")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if err := e.ReplaceAll(t.Context(), e.Document.Snapshot().Revision, search.Request{Pattern: "a", CaseSensitive: true}, "b", 1); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	// Считается TotalAlloc за операцию, а не resident память. Обычная и race
	// сборки имеют отдельные пороги; правильность байтов проверяется ниже независимо.
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("выделено байтов=%d, бюджет=%d", allocated, replaceAllAllocationBudget)
	if allocated > replaceAllAllocationBudget {
		t.Fatal("выделено байтов", allocated, "бюджет", replaceAllAllocationBudget)
	}
	var tail [2]byte
	if _, err := (source.RootRawReader{Root: e.Root, Resolver: e.Resolver()}).ReadAt(t.Context(), tail[:], size-1); err != nil {
		t.Fatal(err)
	}
	if e.Root.Stats().StoredBytes != size+1 || tail != [2]byte{0x80, 'b'} {
		t.Fatal(e.Root.Stats().StoredBytes, tail)
	}
}

func TestDesktopNoticeEncodingMessages(t *testing.T) {
	for _, scenario := range []struct {
		err  error
		want string
	}{
		{err: fmt.Errorf("открытие: %w", source.ErrBOM), want: "Файл не содержит BOM, требуемого выбранной кодировкой."},
		{err: fmt.Errorf("чтение: %w", source.ErrInvalidEncoding), want: "Недопустимые байты или параметры кодировки; операция остановлена."},
		{err: fmt.Errorf("сохранение: %w", source.ErrUnrepresentable), want: "Символ или недопустимый байт не представим в целевой кодировке; операция остановлена."},
		{err: errUTF16Tail, want: "Неполная единица UTF-16 может находиться только в конце документа."},
	} {
		if got := desktopNotice(scenario.err); got != scenario.want {
			t.Fatal(scenario.err, got)
		}
	}
}

// TestConvertToUTF8KeepsTextAndAcceptsUnrepresentable переводит документ CP1251
// в UTF-8: прежний текст и его байты сохраняются, символ вне CP1251 вставляется,
// а Undo возвращает прежнюю кодировку.
func TestConvertToUTF8KeepsTextAndAcceptsUnrepresentable(t *testing.T) {
	e, _ := testEditor(t, document.CP1251, "я")
	if err := replaceStored(t, e, 1, 1, "😀"); !errors.Is(err, source.ErrUnrepresentable) {
		t.Fatal(err)
	}
	group, err := e.History.NextGroupID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = e.ConvertToUTF8(t.Context(), e.Document.Snapshot().Revision, group); err != nil {
		t.Fatal(err)
	}
	if format := e.Document.Snapshot().Format; format.Encoding != document.UTF8 || format.BOM || e.Root.Format() != format {
		t.Fatal(format, e.Root.Format())
	}
	if err = replaceStored(t, e, 1, 1, "😀"); err != nil {
		t.Fatal(err)
	}
	if got := rootRaw(t, e); !bytes.Equal(got, []byte("\xff\xf0\x9f\x98\x80")) {
		t.Fatalf("%x", got)
	}
	whole, err := e.WholeRange(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var text []byte
	if err = e.StreamUTF8(t.Context(), whole, func(data []byte) error { text = append(text, data...); return nil }); err != nil || string(text) != "я😀" {
		t.Fatalf("%q %v", text, err)
	}
}
