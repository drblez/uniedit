package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

func saveBindingFixture() SaveBinding {
	value := sessionDocumentFixture()
	return SaveBinding{Document: value.Document, Root: value.Root, History: value.History, Catalogue: value.Catalogue, RecoveryGeneration: 1, NewSourceID: 7}
}
func saveEvidenceFixture() platform.SaveEvidence {
	return platform.SaveEvidence{OperationID: 99, Destination: "/tmp/output.txt", Temp: "save.tmp", Backup: "snapshot.bak", Stage: platform.SavePrepared, TempIdentity: source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 2}, TempBytes: 3, TempSHA256: sha256.Sum256([]byte("new"))}
}
func saveJournalFixture(t *testing.T, path string) (*walBytes, *SaveJournal, []uint64) {
	t.Helper()
	ctx := context.Background()
	file := &walBytes{}
	journal, err := CreateSaveJournal(ctx, file, 99, saveBindingFixture(), func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	e := saveEvidenceFixture()
	if path != "" {
		e.Destination = path
	}
	var ends []uint64
	for _, stage := range []struct {
		stage platform.SaveStage
		armed bool
	}{{platform.SavePrepared, false}, {platform.SaveVersionChecked, false}, {platform.SaveVersionChecked, true}, {platform.SavePublishedStage, true}, {platform.SaveDurable, true}} {
		e.Stage = stage.stage
		e.Armed = stage.armed
		if err = journal.RecordSave(ctx, e); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, uint64(len(file.data)))
	}
	return file, journal, ends
}

type saveCapture struct {
	commits, rejects uint64
	destBytes        uint64
	digest           hash.Hash
	maxChunk         int
}

func (s *saveCapture) Begin(ctx context.Context, operation, sequence uint64) error { return ctx.Err() }
func (s *saveCapture) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	s.maxChunk = max(s.maxChunk, len(data))
	if tag == 3 {
		s.destBytes += uint64(len(data))
		if s.digest != nil {
			_, _ = s.digest.Write(data)
		}
	}
	return ctx.Err()
}
func (s *saveCapture) Commit(ctx context.Context, b SaveBinding, e platform.SaveEvidence) error {
	s.commits++
	return ctx.Err()
}
func (s *saveCapture) Reject(ctx context.Context, operation uint64, cause error) error {
	s.rejects++
	return ctx.Err()
}
func TestSaveJournalStreamedRecordsKeepBindingAndCheckAllPaths(t *testing.T) {
	path := "/" + strings.Repeat("я", 1<<20)
	file, journal, _ := saveJournalFixture(t, path)
	before := sha256.Sum256(file.data)
	sink := &saveCapture{digest: sha256.New()}
	result, err := ReadSaveJournal(context.Background(), file, sink)
	if err != nil || !result.Complete || result.Records != 5 || result.Last.Stage != platform.SaveDurable || !result.Last.Armed || result.Binding != saveBindingFixture() || result.Seal != journal.previous || sink.commits != 5 || sink.rejects != 0 || sink.destBytes != uint64(5*len(path)) || sink.maxChunk > manifestPayloadBytes || before != sha256.Sum256(file.data) {
		t.Fatal(result, err, sink)
	}
	if result.Last.Destination != "" || result.PathSHA[0] != savePathSHA(path) {
		t.Fatal("reader материализовал путь или потерял hash")
	}
}
func TestSaveJournalEveryLastRecordCutKeepsVerifiedPrefix(t *testing.T) {
	file, _, ends := saveJournalFixture(t, "")
	for cut := ends[3]; cut < uint64(len(file.data)); cut++ {
		input := &walBytes{data: file.data[:cut]}
		sink := &saveCapture{}
		result, err := ReadSaveJournal(context.Background(), input, sink)
		if cut == ends[3] {
			if err != nil || result.Records != 4 {
				t.Fatal(cut, result, err)
			}
			continue
		}
		if err == nil || result.Records != 4 || result.Last.Stage != platform.SavePublishedStage || sink.commits != 4 {
			t.Fatal(cut, result, err)
		}
	}
}
func TestSaveJournalCorruptMiddleAndUnknownSchemaNeverWriteInput(t *testing.T) {
	for _, scenario := range []string{"middle", "footer", "schema", "sequence", "chain"} {
		t.Run(scenario, func(t *testing.T) {
			file, _, ends := saveJournalFixture(t, "")
			at := ends[0]
			switch scenario {
			case "middle":
				file.data[at+saveEnvelopeBytes+manifestHeaderBytes+40] ^= 1
			case "footer":
				file.data[ends[1]-1] ^= 1
			case "schema":
				file.data[4] = 2
			case "sequence":
				file.data[at+16] = 9
			case "chain":
				file.data[at+32] ^= 1
			}
			before := sha256.Sum256(file.data)
			sink := &saveCapture{}
			result, err := ReadSaveJournal(context.Background(), file, sink)
			if err == nil || before != sha256.Sum256(file.data) {
				t.Fatal(result, err)
			}
			if scenario == "schema" {
				if !errors.Is(err, ErrSaveJournalSchema) || result.Records != 0 {
					t.Fatal(result, err)
				}
			} else if result.Records != 1 || sink.commits != 1 {
				t.Fatal(result, err)
			}
		})
	}
}

func TestSaveJournalRequiresIndependentBackupBeforeArmed(t *testing.T) {
	ctx := context.Background()
	binding := saveBindingFixture()
	e := saveEvidenceFixture()
	binding.Options = platform.SaveOptions{Existing: true, Expected: source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 8}, HasFullHash: true, FullHash: sha256.Sum256([]byte("old"))}}
	file := &walBytes{}
	journal, err := CreateSaveJournal(ctx, file, 99, binding, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = journal.RecordSave(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.Options = binding.Options
	e.Stage = platform.SaveVersionChecked
	if err = journal.RecordSave(ctx, e); err != nil {
		t.Fatal(err)
	}
	prefix := len(file.data)
	e.Armed = true
	if err = journal.RecordSave(ctx, e); err == nil || len(file.data) != prefix {
		t.Fatal("Armed без backup принят", err)
	}
	e.BackupIdentity = source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 9}
	if err = journal.RecordSave(ctx, e); err != nil {
		t.Fatal(err)
	}
}
func TestSaveJournalRejectsChangedParticipantsBeforeWritingAndBeforeReplayCommit(t *testing.T) {
	ctx := context.Background()
	file := &walBytes{}
	journal, err := CreateSaveJournal(ctx, file, 99, saveBindingFixture(), func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	e := saveEvidenceFixture()
	if err = journal.RecordSave(ctx, e); err != nil {
		t.Fatal(err)
	}
	prefix := len(file.data)
	e.Stage = platform.SaveVersionChecked
	bad := e
	bad.Temp = "different.tmp"
	if err = journal.RecordSave(ctx, bad); !errors.Is(err, document.ErrStale) || len(file.data) != prefix {
		t.Fatal(err)
	}
	bad = e
	bad.TempIdentity.FileLow++
	if err = journal.RecordSave(ctx, bad); err == nil || len(file.data) != prefix {
		t.Fatal(err)
	}
	// Поддельный, но checksum-valid второй record не достигает consumer Commit.
	journal.binding.NewSourceID++
	if err = journal.RecordSave(ctx, e); err != nil {
		t.Fatal(err)
	}
	sink := &saveCapture{}
	result, err := ReadSaveJournal(ctx, file, sink)
	if err == nil || result.Records != 1 || sink.commits != 1 || sink.rejects != 1 {
		t.Fatal(result, err, sink)
	}
}

type saveFault struct {
	walBytes
	failSync, corruptRead bool
}

func (f *saveFault) Sync(context.Context) error {
	if f.failSync {
		return platform.ErrSaveConflict
	}
	return nil
}
func (f *saveFault) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	n, err := f.walBytes.ReadAt(ctx, data, offset)
	if f.corruptRead && n > 0 {
		data[n-1] ^= 1
	}
	return n, err
}
func TestSaveJournalBarrierAndWriteFailuresPoisonWithoutRetry(t *testing.T) {
	ctx := context.Background()
	if _, err := CreateSaveJournal(ctx, &walBytes{}, 99, saveBindingFixture(), func(context.Context) error { return platform.ErrSaveConflict }); err == nil {
		t.Fatal("ошибка durable имени проигнорирована")
	}
	for _, scenario := range []string{"short-write", "sync", "reread"} {
		t.Run(scenario, func(t *testing.T) {
			file := &saveFault{}
			journal, err := CreateSaveJournal(ctx, file, 99, saveBindingFixture(), func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "short-write":
				file.short = true
			case "sync":
				file.failSync = true
			case "reread":
				file.corruptRead = true
			}
			if err = journal.RecordSave(ctx, saveEvidenceFixture()); err == nil || !journal.failed || journal.sequence != 0 {
				t.Fatal(err)
			}
			file.short = false
			file.failSync = false
			file.corruptRead = false
			bytes := len(file.data)
			if err = journal.RecordSave(ctx, saveEvidenceFixture()); err == nil || len(file.data) != bytes {
				t.Fatal("retry записал poisoned journal", err)
			}
		})
	}
}
