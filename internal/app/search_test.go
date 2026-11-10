package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// searchRootResolver удерживает только малые immutable stores синтетического теста.
type searchRootResolver map[uint64]*document.ImmutableStore

// WithPiece передаёт именно запрошенный immutable store без второго полного текста.
func (r searchRootResolver) WithPiece(ctx context.Context, piece document.Piece, consume func(*document.ImmutableStore) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return consume(r[piece.StoreID])
}

// prepareSearchSink связывает реальные domain root/matcher/store/journal поверх
// небольших управляемых файлов, не заменяя проверку реальных workers integration.
func prepareSearchSink(t *testing.T, e *Editor) (search.Job, *result.Store, *SearchCheckpointJournal, *editTestFile) {
	t.Helper()
	state := e.Document.Snapshot()
	version := search.SearchVersion{DocumentID: state.ID, RootID: e.Root.ID(), Revision: state.Revision}
	input, err := search.NewRootInput(version, e.Root, e.Resolver(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request := search.SearchRequest{ID: 1, Pattern: "ERROR", CaseSensitive: true, Scope: search.CurrentScope, Versions: []search.SearchVersion{version}}
	query, err := search.QueryHash(request, input.Format)
	if err != nil {
		t.Fatal(err)
	}
	store, err := result.Create(t.Context(), result.Backends{Metadata: &editTestFile{}, Payload: &editTestFile{}, Index: &editTestFile{}}, result.Identity{SetID: 1, Generation: 5, QuerySHA256: query})
	if err != nil {
		t.Fatal(err)
	}
	backend := &editTestFile{}
	journal, err := OpenSearchCheckpointJournal(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := NewSearchResultSink(store, 99, version, input.Coordinates, journal)
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := search.NewMatcher(t.Context(), request, func(ctx context.Context, _ uint64) (func(), error) { return func() {}, ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(matcher.Close)
	job := search.Job{Request: request, Input: input, Sink: sink, ScanLine: func(ctx context.Context, line search.PreparedLine, emit func(search.Match) error) error {
		return matcher.ScanStream(ctx, func(send func([]byte) error) error { return line.Stream(ctx, send) }, emit)
	}}
	return job, store, journal, backend
}

// TestFullSearchReadsDirtyRootAndKeepsDocument ищет несохранённую вставку и
// проверяет immutable текст результата, общую историю и отсутствие Save/правок.
func TestFullSearchReadsDirtyRootAndKeepsDocument(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, "original\nother")
	span, err := e.MapUTF8Range(t.Context(), 0, 8)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Replace(t.Context(), e.Document.Snapshot().Revision, span, 7, func(emit func([]byte) error) error { return emit([]byte("dirty ERROR")) }); err != nil {
		t.Fatal(err)
	}
	before := e.Document.Snapshot()
	root := e.Root.Reference()
	job, store, journal, _ := prepareSearchSink(t, e)
	report, err := job.Run(t.Context())
	if err != nil || !report.Completed || report.Progress.Rows != 1 || report.Progress.Matches != 1 {
		t.Fatal(report, err)
	}
	rows, err := store.ReadPage(t.Context(), 0, 10)
	if err != nil || len(rows) != 1 || rows[0].SourceLine != 1 || rows[0].Version.Revision != before.Revision || rows[0].Version.RootID != before.RootID {
		t.Fatal(rows, err)
	}
	text := ""
	if err = store.ReadPayload(t.Context(), rows[0].PayloadRef, 0, rows[0].PayloadRef.Length, func(data []byte) error { text += string(data); return nil }); err != nil || text != "dirty ERROR" {
		t.Fatal(text, err)
	}
	checkpoint, err := journal.Load(t.Context())
	if err != nil || checkpoint.ConfirmedRows != 1 || checkpoint.RootPosition.RootID != e.Root.ID() {
		t.Fatal(checkpoint, err)
	}
	if after := e.Document.Snapshot(); after.Revision != before.Revision || after.Dirty != before.Dirty || after.RootID != before.RootID || e.Root.Reference() != root {
		t.Fatal("поиск изменил документ", before, after)
	}
}

// TestFullSearchRootResumeDoesNotRepeatRows связывает реальный root/store/journal
// с повтором после ошибки строки; уже подтверждённые 128 строк не дублируются.
func TestFullSearchRootResumeDoesNotRepeatRows(t *testing.T) {
	e, _ := testEditor(t, document.UTF16LE, strings.Repeat("ERROR\r\n", 260))
	job, store, journal, _ := prepareSearchSink(t, e)
	scan := job.ScanLine
	failure := errors.New("TimeLimit")
	job.ScanLine = func(ctx context.Context, line search.PreparedLine, emit func(search.Match) error) error {
		if line.Number == 129 {
			return failure
		}
		return scan(ctx, line, emit)
	}
	report, err := job.Run(t.Context())
	if !errors.Is(err, failure) || report.Completed || report.Checkpoint == nil || report.Checkpoint.ConfirmedRows != 128 || store.Boundary().Rows != 128 {
		t.Fatal(report, err)
	}
	checkpoint, err := journal.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sink, err := NewSearchResultSink(store, 99, job.Input.Version, job.Input.Coordinates, journal)
	if err != nil {
		t.Fatal(err)
	}
	job.Sink, job.ScanLine, job.Resume = sink, scan, &checkpoint
	report, err = job.Run(t.Context())
	if err != nil || !report.Completed || report.Progress.Rows != 260 || report.Progress.Matches != 260 {
		t.Fatal(report, err)
	}
	for first := uint64(0); first < 260; {
		rows, err := store.ReadPage(t.Context(), first, 128)
		if err != nil || len(rows) == 0 {
			t.Fatal(err)
		}
		for i, row := range rows {
			if row.SourceLine != first+uint64(i)+1 {
				t.Fatal(first, i, row.SourceLine)
			}
		}
		first += uint64(len(rows))
	}
}

// shortSearchJournalFile имитирует обрыв новой slot записи после фактического префикса.
type shortSearchJournalFile struct {
	editTestFile
	short bool
}

// WriteAt записывает управляемую половину data, сохраняя прежний другой slot.
func (f *shortSearchJournalFile) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if f.short {
		return f.editTestFile.WriteAt(ctx, data[:len(data)/2], offset)
	}
	return f.editTestFile.WriteAt(ctx, data, offset)
}

// TestSearchJournalTornSlotRetainsPriorCheckpoint проверяет первый/второй слоты,
// short write, запрет слепого повтора и новый owner после обследования.
func TestSearchJournalTornSlotRetainsPriorCheckpoint(t *testing.T) {
	e, _ := testEditor(t, document.UTF8, "ERROR\n")
	job, _, _, _ := prepareSearchSink(t, e)
	report, err := job.Run(t.Context())
	if err != nil || report.Checkpoint == nil {
		t.Fatal(err)
	}
	first := *report.Checkpoint
	backend := &shortSearchJournalFile{}
	journal, err := OpenSearchCheckpointJournal(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.Save(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.CommittedStoreOffset += 96
	second.ConfirmedRows++
	backend.short = true
	if err = journal.Save(t.Context(), second); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if err = journal.Save(t.Context(), second); !errors.Is(err, document.ErrStoreFailed) {
		t.Fatal(err)
	}
	backend.short = false
	recovered, err := OpenSearchCheckpointJournal(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := recovered.Load(t.Context())
	if err != nil || checkpoint.CommittedStoreOffset != first.CommittedStoreOffset {
		t.Fatal(checkpoint, err)
	}
	if err = recovered.Restore(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err = recovered.Save(t.Context(), second); err != nil {
		t.Fatal(err)
	}
}

// TestSearchMixedEncodingRootHasExactPositions проверяет единый проход по UTF-8,
// CP1251 и UTF-16BE pieces, CRLF через их границу и точные диапазоны каждого hit.
func TestSearchMixedEncodingRootHasExactPositions(t *testing.T) {
	pages, err := document.OpenPageStore(t.Context(), &editTestFile{}, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	resolver := searchRootResolver{}
	var pieces []document.Piece
	var expectedRaw bytes.Buffer
	for i, fixture := range []struct {
		encoding document.Encoding
		text     string
	}{{document.UTF8, "я"}, {document.CP1251, "я\r"}, {document.UTF16BE, "\n🙂"}} {
		encoder, err := source.NewPieceEncoder(fixture.encoding)
		if err != nil {
			t.Fatal(err)
		}
		var data bytes.Buffer
		if err = encoder.Feed(t.Context(), []byte(fixture.text), true, func(part []byte) error { _, err := data.Write(part); return err }); err != nil {
			t.Fatal(err)
		}
		builder, err := document.NewStoreBuilder(t.Context(), pages, &editTestFile{}, uint64(i+1), 1, document.BasePiece, fixture.encoding)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(t.Context(), data.Bytes()); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		piece, err := store.Piece(0, uint64(data.Len()), document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, piece)
		resolver[uint64(i+1)] = store
		expectedRaw.Write(data.Bytes())
	}
	next := 0
	root, err := document.CreateRoot(t.Context(), pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{Count: uint64(len(pieces)), Next: func(context.Context) (document.Piece, error) {
		piece := pieces[next]
		next++
		return piece, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	coordinates := &search.RootCoordinates{Root: root}
	var raw bytes.Buffer
	count := 0
	err = search.ScanRootLines(t.Context(), root, resolver, nil, func(offset uint64, data []byte) error {
		if offset != uint64(raw.Len()) {
			t.Fatal(offset, raw.Len())
		}
		_, err := raw.Write(data)
		return err
	}, func(line search.PreparedLine) error {
		count++
		mapper, err := search.NewLineMapper(line, coordinates, 1)
		if err != nil {
			return err
		}
		hits := []search.Match{{Start: 0, End: 2}, {Start: 2, End: 4}}
		if count == 2 {
			hits = []search.Match{{Start: 0, End: 4}}
		}
		for i, hit := range hits {
			mapped, err := mapper.Map(t.Context(), hit)
			if err != nil {
				return err
			}
			wantStart, wantEnd := uint64(0), uint64(2)
			if i == 1 {
				wantStart, wantEnd = 2, 3
			}
			if count == 2 {
				wantStart, wantEnd = 6, 10
			}
			if mapped.RawStart != wantStart || mapped.RawEnd != wantEnd || mapped.UTF8Start != line.UTF8Start+hit.Start {
				t.Fatal(count, i, mapped)
			}
			provenance, _ := document.NewProvenance(root)
			var text bytes.Buffer
			if err := source.ReadRootUTF8(t.Context(), provenance, mapped.Range, resolver, func(part []byte) error { _, err := text.Write(part); return err }); err != nil {
				return err
			}
			want := "я"
			if count == 2 {
				want = "🙂"
			}
			if text.String() != want {
				t.Fatal(text.String(), want)
			}
		}
		return nil
	})
	if err != nil || count != 2 || !bytes.Equal(raw.Bytes(), expectedRaw.Bytes()) {
		t.Fatal(count, err, raw.Bytes(), expectedRaw.Bytes())
	}
	reader := source.RootRawReader{Root: root, Resolver: resolver}
	for start := 0; start < expectedRaw.Len(); start++ {
		for length := 1; length <= expectedRaw.Len()-start; length++ {
			data := make([]byte, length)
			if n, err := reader.ReadAt(t.Context(), data, int64(start)); err != nil || n != length || !bytes.Equal(data, expectedRaw.Bytes()[start:start+length]) {
				t.Fatal("raw prefix reader", start, length, n, err)
			}
		}
	}
}
