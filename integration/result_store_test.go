//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// resultTestFile — реальный файл с управляемыми отказами только для контрактных тестов.
type resultTestFile struct {
	file                *os.File
	failWrite, failSync error
	failShrink          error
	shortWrite          bool
	maxTransfer         int
	readBytes           uint64
}

// Shrink моделирует контролируемое усечение собственного хвоста и его отказ.
func (f *resultTestFile) Shrink(ctx context.Context, size uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failShrink != nil {
		return f.failShrink
	}
	current, err := f.Size(ctx)
	if err != nil {
		return err
	}
	if size > current || size > math.MaxInt64 {
		return result.ErrInvalid
	}
	return f.file.Truncate(int64(size))
}

// Size возвращает фактическую длину backend, проверяя ctx до вызова ОС.
func (f *resultTestFile) Size(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := f.file.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(info.Size()), nil
}

// ReadAt учитывает максимальную порцию и сохраняет EOF исходного файла.
func (f *resultTestFile) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	f.maxTransfer = max(f.maxTransfer, len(data))
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, err := f.file.ReadAt(data, offset)
	f.readBytes += uint64(n)
	return n, err
}

// WriteAt внедряет ошибку или short write до обычной записи в изолированный файл.
func (f *resultTestFile) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	f.maxTransfer = max(f.maxTransfer, len(data))
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.failWrite != nil {
		return 0, f.failWrite
	}
	if f.shortWrite {
		return len(data) - 1, nil
	}
	return f.file.WriteAt(data, offset)
}

// Sync моделирует отказ durability, не подменяя его успешным CommitBatch.
func (f *resultTestFile) Sync(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failSync != nil {
		return f.failSync
	}
	return f.file.Sync()
}

// resultFiles создаёт три независимых файла и удерживает их до окончания теста.
func resultFiles(t *testing.T) (result.Backends, [3]*resultTestFile) {
	t.Helper()
	return resultFilesIn(t, t.TempDir())
}

// resultFilesIn позволяет нагрузочному тесту использовать локальный диск вместо tmpfs.
func resultFilesIn(t *testing.T, base string) (result.Backends, [3]*resultTestFile) {
	t.Helper()
	var files [3]*resultTestFile
	for i, name := range []string{"metadata", "payload", "index"} {
		file, err := os.OpenFile(filepath.Join(base, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		})
		files[i] = &resultTestFile{file: file}
	}
	return result.Backends{Metadata: files[0], Payload: files[1], Index: files[2]}, files
}

// TestMillionResultRowsHaveBoundedCache проверяет миллион metadata записей на
// диске и точный дальний доступ. Полный RAM массив проявился бы после GC в live heap.
func TestMillionResultRowsHaveBoundedCache(t *testing.T) {
	root := os.Getenv("UNIEDIT_TEST_LOCAL_DIR")
	if !filepath.IsAbs(root) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_LOCAL_DIR на локальном диске")
	}
	base, err := os.MkdirTemp(root, "million-results-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	backends, _ := resultFilesIn(t, base)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	row := resultRow(t, store, "ERROR", 1)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	const total = 1000000
	batch := make([]result.ResultRow, 128)
	for first := 0; first < total; {
		count := min(len(batch), total-first)
		for i := 0; i < count; i++ {
			batch[i] = row
			batch[i].SourceLine = uint64(first + i + 1)
		}
		if err = store.CommitBatch(t.Context(), batch[:count]); err != nil {
			t.Fatal(first, err)
		}
		if stats := store.Stats(); stats.CacheBytes > result.CacheBudget {
			t.Fatal(stats)
		}
		first += count
	}
	if boundary := store.Boundary(); boundary.Rows != total || boundary.Matches != total {
		t.Fatal(boundary)
	}
	for _, first := range []uint64{0, 127, 128, 555555, 999999} {
		rows, err := store.ReadPage(t.Context(), first, 1)
		if err != nil || len(rows) != 1 || rows[0].SourceLine != first+1 {
			t.Fatal(first, rows, err)
		}
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc+24<<20 {
		t.Fatal("live heap вырос как массив набора", before.HeapAlloc, after.HeapAlloc)
	}
	// Полный экспортный проход читает metadata постранично и весь immutable payload;
	// writer сверяет номера/порядок, не удерживая миллион строк в bytes.Buffer.
	exported := uint64(0)
	for first := uint64(0); first < total; {
		rows, err := store.ReadPage(t.Context(), first, 256)
		if err != nil || len(rows) == 0 {
			t.Fatal(first, err)
		}
		for _, stored := range rows {
			if stored.SourceLine != exported+1 {
				t.Fatal("порядок", exported, strconv.FormatUint(stored.SourceLine, 10))
			}
			text := ""
			if err := store.ReadPayload(t.Context(), stored.PayloadRef, 0, stored.PayloadRef.Length, func(part []byte) error { text += string(part); return nil }); err != nil || text != "ERROR" {
				t.Fatal(exported, text, err)
			}
			exported++
		}
		first += uint64(len(rows))
	}
	if exported != total {
		t.Fatal(exported)
	}
	t.Logf("RESULT_STORE rows=%d cache_bytes=%d live_heap_before=%d live_heap_after=%d metadata_bytes=%d", exported, store.Stats().CacheBytes, before.HeapAlloc, after.HeapAlloc, store.Boundary().MetadataBytes)
}

// TestResultRecoveryIgnoresOnlyUnconfirmedTail сохраняет полный префикс после
// оборванного Commit и отклоняет повреждённую подтверждённую metadata.
func TestResultRecoveryIgnoresOnlyUnconfirmedTail(t *testing.T) {
	backends, files := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	row := resultRow(t, store, "confirmed", 1)
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	before := store.Boundary()
	if _, err = files[2].file.WriteAt([]byte("partial"), int64(before.IndexBytes)); err != nil {
		t.Fatal(err)
	}
	recovered, err := result.Open(t.Context(), backends, resultIdentity())
	if err != nil || recovered.Boundary() != before || !recovered.Stats().Tail {
		t.Fatal(recovered, err)
	}
	if _, err = files[0].file.WriteAt([]byte("X"), int64(before.MetadataBytes-1)); err != nil {
		t.Fatal(err)
	}
	if _, err = result.Open(t.Context(), backends, resultIdentity()); !errors.Is(err, result.ErrCorrupt) {
		t.Fatal(err)
	}
}

// resultIdentity фиксирует независимый hash запроса тестового набора.
func resultIdentity() result.Identity {
	return result.Identity{SetID: 7, Generation: 1, QuerySHA256: sha256.Sum256([]byte("test-query"))}
}

// resultRow готовит единственную строку с дисковыми текстом и диапазонами.
func resultRow(t *testing.T, store *result.Store, text string, line uint64) result.ResultRow {
	return resultRowContext(t, t.Context(), store, text, line)
}

// resultRowContext сохраняет operation binding настоящих worker backends.
func resultRowContext(t *testing.T, ctx context.Context, store *result.Store, text string, line uint64) result.ResultRow {
	t.Helper()
	payload, err := store.AppendPayload(ctx, func(emit func([]byte) error) error { return emit([]byte(text)) })
	if err != nil {
		t.Fatal(err)
	}
	span := document.DocRange{Start: document.DocPosition{RootID: 1, PieceID: 1}, End: document.DocPosition{RootID: 1, PieceID: 1, Offset: uint64(len(text))}}
	left := 1
	ranges, err := store.AppendRanges(ctx, func() (result.MatchRange, bool, error) {
		if left == 0 {
			return result.MatchRange{}, false, nil
		}
		left--
		return result.MatchRange{Revision: 1, Range: span, UTF8Start: document.Count{Known: true}, UTF8End: document.Count{Known: true, Value: uint64(len(text))}}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.ResultRow{SourceID: 3, SourceLine: line, Version: search.SearchVersion{DocumentID: 2, RootID: 1, Revision: 1}, Range: span, PayloadRef: payload, MatchRangesRef: ranges}
}

// TestResultStoreDurableRowsAndImmutablePayload проверяет random pages, восстановление
// и независимость старого текста от любых будущих изменений исходного файла.
func TestResultStoreDurableRowsAndImmutablePayload(t *testing.T) {
	backends, files := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	row := resultRow(t, store, "old я ERROR", 9876543210)
	sourcePath := filepath.Join(t.TempDir(), "source.txt")
	if err = os.WriteFile(sourcePath, []byte("old я ERROR"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	boundary := store.Boundary()
	if boundary.Rows != 1 || boundary.Matches != 1 {
		t.Fatal(boundary)
	}
	if err = os.WriteFile(sourcePath, []byte("новый текст источника"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := result.Open(t.Context(), backends, resultIdentity())
	if err != nil || reopened.Boundary() != boundary {
		t.Fatal(err)
	}
	rows, err := reopened.ReadPage(t.Context(), 0, 256)
	if err != nil || len(rows) != 1 || rows[0].SourceLine != row.SourceLine {
		t.Fatal(rows, err)
	}
	var text bytes.Buffer
	if err = reopened.ReadPayload(t.Context(), rows[0].PayloadRef, 0, rows[0].PayloadRef.Length, func(part []byte) error { _, err := text.Write(part); return err }); err != nil || text.String() != "old я ERROR" {
		t.Fatal(text.String(), err)
	}
	rangeCount := 0
	if err = reopened.ReadRanges(t.Context(), row.MatchRangesRef, func(m result.MatchRange) error {
		rangeCount++
		if m.Range != row.Range || !m.UTF8End.Known {
			t.Fatal(m)
		}
		return nil
	}); err != nil || rangeCount != 1 {
		t.Fatal(rangeCount, err)
	}
	set := result.ResultSet{Completeness: result.Completed, Actuality: result.Current, Rows: boundary.Rows}
	set.MarkStale()
	if set.Completeness != result.Completed || set.Actuality != result.Stale || set.Rows != 1 {
		t.Fatal(set)
	}
	for _, file := range files {
		if file.maxTransfer > 256<<10 {
			t.Fatal(file.maxTransfer)
		}
	}
}

// TestResultCommitFailurePreservesConfirmedPrefix проверяет отказ каждого барьера
// payload/metadata/index, short write и запрет последующих записей после неопределённости.
func TestResultCommitFailurePreservesConfirmedPrefix(t *testing.T) {
	for _, stage := range []string{"payload-write", "payload-sync", "metadata-write", "metadata-sync", "index-write", "index-sync", "short-write"} {
		t.Run(stage, func(t *testing.T) {
			backends, files := resultFiles(t)
			store, err := result.Create(t.Context(), backends, resultIdentity())
			if err != nil {
				t.Fatal(err)
			}
			row := resultRow(t, store, "confirmed", 1)
			if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
				t.Fatal(err)
			}
			before := store.Boundary()
			next := resultRow(t, store, "next", 2)
			failure := error(syscall.ENOSPC)
			switch stage {
			case "payload-write":
				files[1].failWrite = failure
			case "payload-sync":
				files[1].failSync = failure
			case "metadata-write":
				files[0].failWrite = failure
			case "metadata-sync":
				files[0].failSync = failure
			case "index-write":
				files[2].failWrite = failure
			case "index-sync":
				files[2].failSync = failure
			case "short-write":
				files[0].shortWrite = true
				failure = io.ErrShortWrite
			}
			if err = store.CommitBatch(t.Context(), []result.ResultRow{next}); !errors.Is(err, failure) || store.Boundary() != before {
				t.Fatal(stage, store.Boundary(), err)
			}
			if err = store.CommitBatch(t.Context(), []result.ResultRow{next}); !errors.Is(err, result.ErrFailed) {
				t.Fatal(err)
			}
			rows, err := store.ReadPage(t.Context(), 0, 256)
			if err != nil || len(rows) != 1 || rows[0].SourceLine != 1 {
				t.Fatal(rows, err)
			}
		})
	}
}

// TestResultPayloadCRCAndWrongGeneration не выдаёт повреждённый текст, даже если
// metadata цела, и не открывает файлы другого поколения как текущий набор.
func TestResultPayloadCRCAndWrongGeneration(t *testing.T) {
	backends, files := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	row := resultRow(t, store, "immutable", 1)
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	if _, err = files[1].file.WriteAt([]byte("X"), int64(row.PayloadRef.Offset+8)); err != nil {
		t.Fatal(err)
	}
	if err = store.ReadPayload(t.Context(), row.PayloadRef, 0, row.PayloadRef.Length, func([]byte) error { t.Fatal("повреждённый payload выдан"); return nil }); !errors.Is(err, result.ErrCorrupt) {
		t.Fatal(err)
	}
	identity := resultIdentity()
	identity.Generation++
	if _, err = result.Open(t.Context(), backends, identity); !errors.Is(err, result.ErrCorrupt) {
		t.Fatal(err)
	}
}

// TestResultRejectsRevisionMismatchBeforeCommit проверяет связь диапазонов с
// версией строки и сохранение uint64 номера без потери точности выше 2^53.
func TestResultRejectsRevisionMismatchBeforeCommit(t *testing.T) {
	backends, _ := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	row := resultRow(t, store, "ERROR", math.MaxUint64)
	wrong := row
	wrong.Version.Revision++
	if err = store.CommitBatch(t.Context(), []result.ResultRow{wrong}); !errors.Is(err, result.ErrInvalid) || store.Boundary().Rows != 0 || store.Stats().Failed {
		t.Fatal(err, store.Boundary(), store.Stats())
	}
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ReadPage(t.Context(), 0, 1)
	if err != nil || len(rows) != 1 || rows[0].SourceLine != math.MaxUint64 {
		t.Fatal(rows, err)
	}
}

// TestIncrementalRangesDoNotMaterializeLineMatches проверяет push-ввод диапазонов
// и запрет interleaving другого blob/Commit до завершения текущей строки.
func TestIncrementalRangesDoNotMaterializeLineMatches(t *testing.T) {
	backends, _ := resultFiles(t)
	store, err := result.Create(t.Context(), backends, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	writer, err := store.StartRanges(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Abort()
	const count = 100001
	for i := 0; i < count; i++ {
		m := result.MatchRange{Revision: 1, Range: document.DocRange{Start: document.DocPosition{RootID: 2, PieceID: 1, Offset: uint64(i)}, End: document.DocPosition{RootID: 2, PieceID: 1, Offset: uint64(i + 1)}}}
		if err = writer.Append(t.Context(), m); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err = store.AppendPayload(t.Context(), func(func([]byte) error) error { t.Fatal("interleaving допущен"); return nil }); !errors.Is(err, result.ErrInvalid) {
		t.Fatal(err)
	}
	ref, err := writer.Finish(t.Context())
	if err != nil || ref.Count != count {
		t.Fatal(ref, err)
	}
	actual := 0
	if err = store.ReadRanges(t.Context(), ref, func(m result.MatchRange) error {
		if m.Range.Start.Offset != uint64(actual) {
			t.Fatal(m)
		}
		actual++
		return nil
	}); err != nil || actual != count {
		t.Fatal(actual, err)
	}
}
