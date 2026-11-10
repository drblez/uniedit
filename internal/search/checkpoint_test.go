package search

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// prefixReader предоставляет управляемое чтение без реального файлового I/O.
type prefixReader []byte

// ReadAt возвращает ровно доступные bytes и EOF на коротком чтении.
func (r prefixReader) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 || offset > int64(len(r)) {
		return 0, io.EOF
	}
	n := copy(data, r[offset:])
	if n != len(data) {
		return n, io.EOF
	}
	return n, nil
}

// searchCheckpoint готовит полную строку и подтверждённый store offset независимо
// от проверяемого сериализатора/валидатора.
func searchCheckpoint(t *testing.T, data []byte) (Checkpoint, SearchRequest) {
	t.Helper()
	version := SearchVersion{DocumentID: 1, RootID: 2, Revision: 3}
	request := SearchRequest{ID: 7, Pattern: "ERROR", Scope: CurrentScope, Versions: []SearchVersion{version}}
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	query, err := QueryHash(request, format)
	if err != nil {
		t.Fatal(err)
	}
	length := uint64(len(data))
	return Checkpoint{Schema: 1, QuerySHA256: query, Version: version, Format: format, ConfirmedRaw: length, PrefixSHA256: sha256.Sum256(data), StoreGeneration: 4, CommittedStoreOffset: 160, ConfirmedRows: 1, Decoder: source.DecoderState{Encoding: document.UTF8, BOMDone: true, InputOffset: length, UTF8Offset: document.Count{Known: true, Value: length}}, Lines: source.LineState{Line: 2, LineStart: length, NextRaw: length}}, request
}

// TestSearchCheckpointRoundTripAndBudgetChange проверяет фиксированную границу
// и разрешённое увеличение regexp бюджета без изменения идентичности запроса.
func TestSearchCheckpointRoundTripAndBudgetChange(t *testing.T) {
	checkpoint, request := searchCheckpoint(t, []byte("ERROR\n"))
	request.ID++
	request.RegexpCallBudget = time.Minute
	query, err := QueryHash(request, checkpoint.Format)
	if err != nil || query != checkpoint.QuerySHA256 {
		t.Fatal(query, err)
	}
	encoded, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeCheckpoint(encoded)
	if err != nil || decoded.PrefixSHA256 != checkpoint.PrefixSHA256 || decoded.CommittedStoreOffset != 160 {
		t.Fatal(decoded, err)
	}
	encoded[len(encoded)-1] ^= 1
	if _, err = DecodeCheckpoint(encoded); !errors.Is(err, ErrCheckpointCorrupt) {
		t.Fatal(err)
	}
	request.Pattern = "different"
	if query, err = QueryHash(request, checkpoint.Format); err != nil || query == checkpoint.QuerySHA256 {
		t.Fatal(query, err)
	}
}

// TestSearchCheckpointResumeChecksVersionAndWholePrefix проверяет изменённый
// префикс, stale root, progress/отмену и продолжение hash без повторного чтения префикса.
func TestSearchCheckpointResumeChecksVersionAndWholePrefix(t *testing.T) {
	data := make([]byte, 200000)
	for i := range data {
		data[i] = 'x'
	}
	data[len(data)-1] = '\n'
	checkpoint, _ := searchCheckpoint(t, data)
	progress := uint64(0)
	hash, err := checkpoint.VerifyResume(t.Context(), prefixReader(data), checkpoint.Version, checkpoint.QuerySHA256, func(done, total uint64) error {
		if done < progress || done > total || total != uint64(len(data)) {
			t.Fatal(done, total, progress)
		}
		progress = done
		return nil
	})
	if err != nil || progress != uint64(len(data)) {
		t.Fatal(progress, err)
	}
	_, _ = hash.Write([]byte("tail"))
	want := sha256.Sum256(append(append([]byte(nil), data...), []byte("tail")...))
	if string(hash.Sum(nil)) != string(want[:]) {
		t.Fatal("hash продолжился с неверной границы")
	}
	data[70000] ^= 1
	if _, err = checkpoint.VerifyResume(t.Context(), prefixReader(data), checkpoint.Version, checkpoint.QuerySHA256, nil); !errors.Is(err, source.ErrStaleSource) {
		t.Fatal(err)
	}
	version := checkpoint.Version
	version.Revision++
	if _, err = checkpoint.VerifyResume(t.Context(), prefixReader(data), version, checkpoint.QuerySHA256, nil); !errors.Is(err, source.ErrStaleSource) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err = checkpoint.VerifyResume(ctx, prefixReader(data), checkpoint.Version, checkpoint.QuerySHA256, func(uint64, uint64) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestSearchCheckpointRejectsPartialCharacterOrLine не позволяет опубликовать
// checkpoint посреди переносимого символа/CRLF либо до durable store boundary.
func TestSearchCheckpointRejectsPartialCharacterOrLine(t *testing.T) {
	checkpoint, _ := searchCheckpoint(t, []byte("x\n"))
	for _, mutate := range []func(*Checkpoint){
		func(c *Checkpoint) { c.Schema = 2 },
		func(c *Checkpoint) { c.Decoder.CarryBytes = 1 },
		func(c *Checkpoint) { c.Lines.PendingCR = true },
		func(c *Checkpoint) { c.Lines.LineStart-- },
		func(c *Checkpoint) { c.CommittedStoreOffset = 0 },
	} {
		copy := checkpoint
		mutate(&copy)
		if _, err := EncodeCheckpoint(copy); err == nil {
			t.Fatal(copy)
		}
	}
}
