package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

type streamSink struct {
	active           uint64
	commits, rejects uint64
	unknownBytes     uint64
	digest           hash.Hash
	deny             uint64
	commitFailure    bool
}

func (s *streamSink) BeginDocument(ctx context.Context, id uint64) error {
	s.active = id
	if id == s.deny {
		return document.ErrBusy
	}
	return ctx.Err()
}
func (s *streamSink) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if len(data) > manifestPayloadBytes {
		return document.ErrInvalid
	}
	if tag == 77 {
		s.unknownBytes += uint64(len(data))
		if s.digest != nil {
			_, _ = s.digest.Write(data)
		}
	}
	return ctx.Err()
}
func (s *streamSink) CommitDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	if uint64(state.Document.ID) != s.active {
		return document.ErrStale
	}
	s.active = 0
	s.commits++
	if s.commitFailure {
		return document.ErrBusy
	}
	return ctx.Err()
}
func (s *streamSink) RejectDocument(ctx context.Context, id uint64, cause error) error {
	s.active = 0
	s.rejects++
	return ctx.Err()
}

func writeStreamItem(t *testing.T, w *ManifestWriter, id uint64, scenario string, opaqueBytes uint64) {
	t.Helper()
	ctx := context.Background()
	value := sessionDocumentFixture()
	value.Document.ID = document.DocumentID(id)
	value.View.DocumentID = value.Document.ID
	if scenario == "path" || scenario == "bad-path" {
		value.Document.SourceID = 1
		value.Source = source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 2}}
	}
	data, err := EncodeSessionDocument(value)
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "bad-id" {
		binary.LittleEndian.PutUint64(data[8:16], id+9)
	}
	prefs, err := EncodeBufferPreferences(BufferPreferences{TabWidth: 4, IndentWidth: 4, Highlight: true})
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "bad-prefs" {
		prefs[3] = 1
	}
	if err = w.BeginDocument(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err = w.WriteFieldBytes(ctx, SessionStateField, data[:]); err != nil {
		t.Fatal(err)
	}
	if scenario == "path" || scenario == "bad-path" {
		// UTF-8 split на границе страницы, включая четыре bytes одной руны.
		path := []byte("/tmp/файл🙂")
		for i := range path {
			if scenario == "bad-path" && i == len(path)-1 {
				path[i] = 0xff
			}
			if err = w.WriteFieldChunk(ctx, SessionSourcePathField, uint64(i), path[i:i+1], i == len(path)-1); err != nil {
				t.Fatal(err)
			}
		}
	}
	if scenario != "missing-prefs" {
		if err = w.WriteFieldBytes(ctx, SessionPreferencesField, prefs[:]); err != nil {
			t.Fatal(err)
		}
	}
	var chunk [manifestPayloadBytes]byte
	for i := range chunk {
		chunk[i] = byte(i)
	}
	for offset := uint64(0); offset < opaqueBytes; {
		n := min(uint64(len(chunk)), opaqueBytes-offset)
		if err = w.WriteFieldChunk(ctx, 77, offset, chunk[:n], offset+n == opaqueBytes); err != nil {
			t.Fatal(err)
		}
		offset += n
	}
	if err = w.CommitDocument(ctx); err != nil {
		t.Fatal(err)
	}
}
func streamManifest(t *testing.T, scenarios []string, opaqueBytes uint64) *walBytes {
	t.Helper()
	file := &walBytes{}
	w, err := CreateManifest(context.Background(), file, ManifestHeader{Generation: 1, Minor: 8, Extra: [48]byte{4, 5, 6}})
	if err != nil {
		t.Fatal(err)
	}
	for i, scenario := range scenarios {
		writeStreamItem(t, w, uint64(i+1), scenario, opaqueBytes)
	}
	if _, err = w.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	return file
}
func TestSessionStreamLocalizesInvalidItemsAndResourceRefusal(t *testing.T) {
	file := streamManifest(t, []string{"ok", "bad-id", "bad-prefs", "missing-prefs", "bad-path", "path", "ok"}, 0)
	sink := &streamSink{deny: 7}
	result, err := ReadSession(context.Background(), file, sink, nil)
	if err != nil || !result.Complete || result.Committed != 2 || result.Rejected != 5 || sink.commits != 2 || sink.rejects != 5 || sink.active != 0 {
		t.Fatal(result, err, sink)
	}
	// Отказ validators тоже локализован до side-effect Commit.
	sink = &streamSink{}
	result, err = ReadSession(context.Background(), streamManifest(t, []string{"ok", "ok"}, 0), sink, func(ctx context.Context, s SessionDocument, p BufferPreferences) error {
		if s.Document.ID == 1 {
			return document.ErrStale
		}
		return nil
	})
	if err != nil || result.Committed != 1 || result.Rejected != 1 || sink.commits != 1 {
		t.Fatal(result, err)
	}
}
func TestSessionStreamCommitFailureIsUncertainAndNeverRetried(t *testing.T) {
	sink := &streamSink{commitFailure: true}
	result, err := ReadSession(context.Background(), streamManifest(t, []string{"ok", "ok"}, 0), sink, nil)
	if err != nil || result.Uncertain != 2 || result.Committed != 0 || sink.commits != 2 || sink.rejects != 0 {
		t.Fatal(result, err)
	}
}
func TestSessionRewritePreservesCompatibleFieldsAndAppliesPreferences(t *testing.T) {
	const opaqueBytes = 2 << 20
	src := streamManifest(t, []string{"ok", "path"}, opaqueBytes)
	original := sha256.Sum256(src.data)
	before := &streamSink{digest: sha256.New()}
	if _, err := ReadSession(context.Background(), src, before, nil); err != nil {
		t.Fatal(err)
	}
	dst, spool := &walBytes{}, &walBytes{}
	result, err := RewriteSession(context.Background(), src, dst, spool, 2, nil, func(ctx context.Context, state SessionDocument, prefs BufferPreferences) (SessionDocument, BufferPreferences, error) {
		prefs.TabWidth = 8
		prefs.ReadOnly = true
		return state, prefs, nil
	})
	if err != nil || result.Seal.Documents != 2 || result.Seal.Generation != 2 || sha256.Sum256(src.data) != original {
		t.Fatal(result, err)
	}
	after := &streamSink{digest: sha256.New()}
	checked, err := ReadSession(context.Background(), dst, after, func(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
		if prefs.TabWidth != 8 || !prefs.ReadOnly {
			return document.ErrInvalid
		}
		return nil
	})
	if err != nil || checked.Header.Minor != 8 || checked.Header.Extra != ([48]byte{4, 5, 6}) || checked.Committed != 2 || after.unknownBytes != 2*opaqueBytes || !equalHashBytes(before.digest.Sum(nil), after.digest.Sum(nil)) {
		t.Fatal(checked, err)
	}
}
func TestSessionRewriteRetainsSeparateValidItemsAndRejectsUnknownMajorBeforeWrites(t *testing.T) {
	src := streamManifest(t, []string{"ok", "bad-id", "ok"}, 0)
	dst, spool := &walBytes{}, &walBytes{}
	result, err := RewriteSession(context.Background(), src, dst, spool, 2, nil, nil)
	if !errors.Is(err, ErrManifestCorrupt) || result.Source.Rejected != 1 || result.Seal.Documents != 2 {
		t.Fatal(result, err)
	}
	read, err := ReadSession(context.Background(), dst, &streamSink{}, nil)
	if err != nil || read.Committed != 2 || read.Rejected != 0 {
		t.Fatal(read, err)
	}
	src.data[4] = 2
	dst, spool = &walBytes{}, &walBytes{}
	if _, err = RewriteSession(context.Background(), src, dst, spool, 2, nil, nil); !errors.Is(err, ErrManifestSchema) || len(dst.data) != 0 || len(spool.data) != 0 {
		t.Fatal("unknown major переписан", err)
	}
}
func TestSessionPreferencesRejectInvalidWidthsAndReservedBytes(t *testing.T) {
	for _, width := range []uint32{0, 1 << 31, ^uint32(0)} {
		if _, err := EncodeBufferPreferences(BufferPreferences{TabWidth: width, IndentWidth: 4}); err == nil {
			t.Fatal(width)
		}
	}
	data, err := EncodeBufferPreferences(BufferPreferences{TabWidth: 4, IndentWidth: 4})
	if err != nil {
		t.Fatal(err)
	}
	data[31] = 1
	if _, err = DecodeBufferPreferences(data[:]); err == nil {
		t.Fatal("reserved bytes приняты")
	}
}

type manifestFaultFile struct {
	walBytes
	corruptRead, failSync bool
}

func (f *manifestFaultFile) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	n, err := f.walBytes.ReadAt(ctx, data, offset)
	if f.corruptRead && n > 0 {
		data[n-1] ^= 1
	}
	return n, err
}
func (f *manifestFaultFile) Sync(context.Context) error {
	if f.failSync {
		return document.ErrStoreFailed
	}
	return nil
}
func TestSessionRewriteCannotSealCorruptScratchOrFailedDestination(t *testing.T) {
	for _, scenario := range []string{"scratch-corrupt", "scratch-short", "output-corrupt", "output-short", "output-sync", "cancel", "edit-error"} {
		t.Run(scenario, func(t *testing.T) {
			src := streamManifest(t, []string{"ok"}, 1024)
			before := sha256.Sum256(src.data)
			dst, spool := &manifestFaultFile{}, &manifestFaultFile{}
			ctx := context.Background()
			var edit SessionEdit
			switch scenario {
			case "scratch-corrupt":
				spool.corruptRead = true
			case "scratch-short":
				spool.short = true
			case "output-corrupt":
				dst.corruptRead = true
			case "output-short":
				dst.short = true
			case "output-sync":
				dst.failSync = true
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "edit-error":
				edit = func(context.Context, SessionDocument, BufferPreferences) (SessionDocument, BufferPreferences, error) {
					return SessionDocument{}, BufferPreferences{}, document.ErrBusy
				}
			}
			result, err := RewriteSession(ctx, src, dst, spool, 2, nil, edit)
			if err == nil || result.Seal != (ManifestSeal{}) || sha256.Sum256(src.data) != before {
				t.Fatal(result, err)
			}
		})
	}
}
func TestSessionStreamingHasNoDocumentCountCutoff(t *testing.T) {
	const documents = 2049
	src := &walBytes{}
	ctx := context.Background()
	writer, err := CreateManifest(ctx, src, ManifestHeader{Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(1); id <= documents; id++ {
		writeStreamItem(t, writer, id, "ok", 0)
	}
	if _, err = writer.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	sink := &streamSink{}
	result, err := ReadSession(ctx, src, sink, nil)
	if err != nil || !result.Complete || result.Committed != documents || sink.active != 0 {
		t.Fatal(result, err)
	}
}

// rewriteFieldsSink сверяет расширения checkpoint без интерпретации opaque поля.
type rewriteFieldsSink struct {
	streamSink
	path, pending []byte
}

// Field принимает путь/фиксированное расширение и продолжает hash opaque данных.
func (s *rewriteFieldsSink) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if tag == SessionSourcePathField {
		s.path = append(s.path, data...)
	}
	if tag == 100 {
		s.pending = append(s.pending, data...)
	}
	return s.streamSink.Field(ctx, tag, offset, data, last)
}

// TestSessionRewriteExplicitFieldsMergeInTagOrder проверяет реальный порядок
// path(2)/preferences(3)/opaque(77)/pending-save(100), удаление поля и auto generation.
func TestSessionRewriteExplicitFieldsMergeInTagOrder(t *testing.T) {
	ctx := context.Background()
	src := streamManifest(t, []string{"path"}, 2<<20)
	original := sha256.Sum256(src.data)
	before := &streamSink{digest: sha256.New()}
	if _, err := ReadSession(ctx, src, before, nil); err != nil {
		t.Fatal(err)
	}
	path := "/new/source.txt"
	pending := []byte("save participant")
	dst, spool := &walBytes{}, &walBytes{}
	result, err := RewriteSessionWithOptions(ctx, src, dst, spool, 0, nil, nil, SessionRewriteOptions{SourcePath: &path, Fields: map[uint32][]byte{100: pending}})
	if err != nil || result.Seal.Generation != 2 {
		t.Fatal(result, err)
	}
	sink := &rewriteFieldsSink{streamSink: streamSink{digest: sha256.New()}}
	checked, err := ReadSession(ctx, dst, sink, nil)
	if err != nil || checked.Committed != 1 || checked.Header.Minor != 8 || checked.Header.Extra != ([48]byte{4, 5, 6}) || string(sink.path) != path || string(sink.pending) != string(pending) || !equalHashBytes(before.digest.Sum(nil), sink.digest.Sum(nil)) || sha256.Sum256(src.data) != original {
		t.Fatal(checked, err)
	}
	next, nextSpool := &walBytes{}, &walBytes{}
	if _, err = RewriteSessionWithOptions(ctx, dst, next, nextSpool, 0, nil, nil, SessionRewriteOptions{Fields: map[uint32][]byte{100: nil}}); err != nil {
		t.Fatal(err)
	}
	final := &rewriteFieldsSink{}
	read, err := ReadSession(ctx, next, final, nil)
	if err != nil || read.Header.Generation != 3 || string(final.path) != path || len(final.pending) != 0 || final.unknownBytes != 2<<20 {
		t.Fatal(read, err)
	}
}
