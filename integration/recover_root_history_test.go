//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strconv"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

type recoveryOwner func(context.Context) error

func (r recoveryOwner) Wait(ctx context.Context) error { return r(ctx) }

type recoveryStoreFile struct{ *actionPageBackend }

func (f recoveryStoreFile) Close(context.Context) error { return f.file.Close() }

type recoveryHead struct {
	root, history document.PageRef
	text          string
	stores        uint64
}
type recoveryFixture struct {
	metadata, wal *actionPageBackend
	baseline      document.PageRef
	raw           map[uint64]*actionPageBackend
	heads         map[uint64]recoveryHead
	ends          map[uint64]uint64
}

func makeRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	ctx := context.Background()
	f := &recoveryFixture{metadata: newEditorPages(t), wal: newEditorPages(t), raw: map[uint64]*actionPageBackend{}, heads: map[uint64]recoveryHead{}, ends: map[uint64]uint64{}}
	pages, err := document.OpenPageStore(ctx, f.metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	create := func(id uint64, text string, kind document.PieceKind) *document.ImmutableStore {
		data := newEditorPages(t)
		f.raw[id] = data
		builder, err := document.NewStoreBuilder(ctx, pages, data, id, 1, kind, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = builder.Append(ctx, []byte(text)); err != nil {
			t.Fatal(err)
		}
		store, err := builder.Seal(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	base := create(1, "base\r\n", document.BasePiece)
	catalogue, err := document.CreateStoreCatalogue(ctx, pages, 7)
	if err != nil {
		t.Fatal(err)
	}
	catalogue, err = catalogue.Put(ctx, base.Descriptor().Seal)
	if err != nil {
		t.Fatal(err)
	}
	f.baseline = catalogue.Reference()
	piece, err := base.Piece(0, base.Descriptor().Bytes, document.Count{}, document.Count{})
	if err != nil {
		t.Fatal(err)
	}
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.CRLF}
	root, err := document.CreateRoot(ctx, pages, 1, format, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }})
	if err != nil {
		t.Fatal(err)
	}
	history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 7, RootID: root.ID(), HistoryID: 1, Mode: document.EditWindowed, Format: format, Recovery: document.Protected})
	if err != nil {
		t.Fatal(err)
	}
	log, err := session.CreateWAL(ctx, f.wal, session.WALBase{DocumentID: 7, Generation: 1, Sequence: 1, Revision: 1, Root: root.Reference(), History: history.Reference()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	currentText := "base\r\n"
	f.heads[1] = recoveryHead{root.Reference(), history.Reference(), currentText, 1}
	f.ends[1] = log.Snapshot().CommittedBytes
	for id := uint64(2); id <= 5; id++ {
		text := "🙂-" + strconv.FormatUint(id, 10) + "\n"
		store := create(id, text, document.AddPiece)
		insert, err := store.Piece(0, store.Descriptor().Bytes, document.Count{}, document.Count{})
		if err != nil {
			t.Fatal(err)
		}
		at, err := root.PositionAtStoredOffset(ctx, root.Stats().StoredBytes)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := document.PrepareTransaction(ctx, doc, root, document.DocRange{Start: at, End: at}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return insert, nil }}, format, nil)
		if err != nil {
			t.Fatal(err)
		}
		used := false
		journal := &session.Journal{Log: log, NewStores: func(context.Context) (session.WALStore, bool, error) {
			if used {
				return session.WALStore{}, false, nil
			}
			used = true
			return session.WALStore{ID: id, Generation: 1, Kind: document.AddPiece, Seal: store.Descriptor().Seal}, true, nil
		}}
		if err = tx.CommitWithJournal(ctx, doc, history, id, journal); err != nil {
			t.Fatal(err)
		}
		root = tx.Root()
		currentText += text
		seq := log.Snapshot().CommittedSequence
		f.heads[seq] = recoveryHead{root.Reference(), history.Reference(), currentText, id}
		f.ends[seq] = log.Snapshot().CommittedBytes
	}
	journal := &session.Journal{Log: log}
	if err = document.UndoDocumentWithJournal(ctx, doc, history, doc.Snapshot().Revision, journal); err != nil {
		t.Fatal(err)
	}
	f.heads[6] = recoveryHead{history.Snapshot().Root, history.Reference(), f.heads[4].text, 5}
	f.ends[6] = log.Snapshot().CommittedBytes
	if err = document.RedoDocumentWithJournal(ctx, doc, history, doc.Snapshot().Revision, journal); err != nil {
		t.Fatal(err)
	}
	f.heads[7] = recoveryHead{history.Snapshot().Root, history.Reference(), f.heads[5].text, 5}
	f.ends[7] = log.Snapshot().CommittedBytes
	if err = log.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	size, err := f.metadata.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.metadata.file.WriteAt([]byte("torn metadata tail"), int64(size)); err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *recoveryFixture) input(t *testing.T) session.RecoveryInput {
	t.Helper()
	return session.RecoveryInput{DocumentID: 7, Generation: 1, Metadata: f.metadata, WAL: f.wal, Draft: newEditorPages(t), Marks: newEditorPages(t), Queue: newEditorPages(t), Catalogue: f.baseline, Owner: recoveryOwner(func(ctx context.Context) error { return ctx.Err() }), Open: func(ctx context.Context, d document.StoreDescriptor) (session.StoreFile, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		original := f.raw[d.ID]
		if original == nil {
			return nil, document.ErrStoreNotFound
		}
		file, err := os.Open(original.file.Name())
		if err != nil {
			return nil, err
		}
		return recoveryStoreFile{&actionPageBackend{file: file}}, nil
	}}
}
func TestRecoverRootHistoryValidatesRealStoresAndKeepsOnlyCommittedPrefix(t *testing.T) {
	for _, scenario := range []string{"complete", "torn-commit", "corrupt-middle", "corrupt-new-store", "corrupt-new-root"} {
		t.Run(scenario, func(t *testing.T) {
			f := makeRecoveryFixture(t)
			expected := uint64(7)
			switch scenario {
			case "torn-commit":
				if err := f.wal.file.Truncate(int64(f.ends[7] - 1)); err != nil {
					t.Fatal(err)
				}
				expected = 6
			case "corrupt-middle":
				at := int64(f.ends[2] + 32 + 17)
				var one [1]byte
				if _, err := f.wal.file.ReadAt(one[:], at); err != nil {
					t.Fatal(err)
				}
				one[0] ^= 1
				if _, err := f.wal.file.WriteAt(one[:], at); err != nil {
					t.Fatal(err)
				}
				expected = 2
			case "corrupt-new-root":
				ref := f.heads[3].root
				if _, err := f.metadata.file.WriteAt([]byte{0xff}, int64((ref.ID-1)*document.PageBytes+20)); err != nil {
					t.Fatal(err)
				}
				expected = 2
			case "corrupt-new-store":
				if _, err := f.raw[3].file.WriteAt([]byte{'x'}, 0); err != nil {
					t.Fatal(err)
				}
				expected = 2
			}
			beforeMetadata, err := os.ReadFile(f.metadata.file.Name())
			if err != nil {
				t.Fatal(err)
			}
			beforeWAL, err := os.ReadFile(f.wal.file.Name())
			if err != nil {
				t.Fatal(err)
			}
			input := f.input(t)
			recovered, err := session.RecoverRootHistory(context.Background(), input)
			if scenario == "complete" && err != nil || scenario != "complete" && err == nil {
				t.Fatal(scenario, err)
			}
			if recovered == nil || recovered.Root.Reference() != f.heads[expected].root || recovered.History.Reference() != f.heads[expected].history || recovered.Replay.Last.Sequence != expected || recovered.Catalogue.Count() != f.heads[expected].stores || recovered.Copy.TailIgnored != 18 || recovered.VerifiedPages == 0 {
				t.Fatal("неверный recovery prefix", expected, recovered, err)
			}
			resolver := session.CatalogueResolver{Pages: recovered.Pages, Catalogue: recovered.Catalogue, Open: input.Open}
			provenance, err := document.NewProvenance(recovered.Root)
			if err != nil {
				t.Fatal(err)
			}
			span, err := provenance.WholeRange(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var text []rune
			if err = source.ReadRootRunes(context.Background(), provenance, span, resolver, func(r source.RootRune) error { text = append(text, r.Value); return nil }); err != nil || string(text) != f.heads[expected].text {
				t.Fatal(string(text), err)
			}
			afterMetadata, err := os.ReadFile(f.metadata.file.Name())
			if err != nil {
				t.Fatal(err)
			}
			afterWAL, err := os.ReadFile(f.wal.file.Name())
			if err != nil {
				t.Fatal(err)
			}
			if sha256.Sum256(beforeMetadata) != sha256.Sum256(afterMetadata) || sha256.Sum256(beforeWAL) != sha256.Sum256(afterWAL) {
				t.Fatal("оригинальные metadata/WAL переписаны")
			}
		})
	}
}
func TestRecoverRootHistoryRefusesMissingWaitUnknownSchemaAndBadBase(t *testing.T) {
	for _, scenario := range []string{"wait", "schema", "base"} {
		t.Run(scenario, func(t *testing.T) {
			f := makeRecoveryFixture(t)
			input := f.input(t)
			stop := errors.New("I/O owner ещё не завершён")
			switch scenario {
			case "wait":
				input.Owner = recoveryOwner(func(context.Context) error { return stop })
			case "schema":
				if _, err := f.wal.file.WriteAt([]byte{2, 0}, 4); err != nil {
					t.Fatal(err)
				}
			case "base":
				if _, err := f.raw[1].file.WriteAt([]byte{'x'}, 0); err != nil {
					t.Fatal(err)
				}
			}
			metaReads, walReads := f.metadata.reads, f.wal.reads
			recovered, err := session.RecoverRootHistory(context.Background(), input)
			if recovered != nil || err == nil {
				t.Fatal("непроверенная база объявлена восстановленной", recovered, err)
			}
			if scenario == "wait" && (!errors.Is(err, stop) || f.metadata.reads != metaReads || f.wal.reads != walReads) {
				t.Fatal("чтение до Wait", err)
			}
			if scenario == "schema" && !errors.Is(err, session.ErrWALSchema) {
				t.Fatal(err)
			}
			if scenario != "base" {
				size, err := input.Draft.Size(context.Background())
				if err != nil || size != 0 {
					t.Fatal("draft записан без проверенного header/Wait", size, err)
				}
			}
		})
	}
}

func TestRecoverRootHistoryProgressCanStopBeforePublication(t *testing.T) {
	for _, phase := range []string{"MetadataCopy", "RawStore", "WALReplay"} {
		t.Run(phase, func(t *testing.T) {
			f := makeRecoveryFixture(t)
			input := f.input(t)
			stop := errors.New("пользователь остановил подготовку")
			called := false
			input.Progress = func(value session.RecoveryProgress) error {
				if value.Phase == phase {
					called = true
					return stop
				}
				return nil
			}
			result, err := session.RecoverRootHistory(context.Background(), input)
			if !called || !errors.Is(err, stop) {
				t.Fatal(phase, called, err)
			}
			if phase == "WALReplay" && (result == nil || result.Replay.Last.Sequence != 1 || result.Root.Reference() != f.heads[1].root) {
				t.Fatal("отмена опубликовала новый root", result)
			}
			if phase != "WALReplay" && result != nil {
				t.Fatal("неполная база выдана за recovery", result)
			}
		})
	}
}
