package session

import (
	"context"
	"crypto/sha256"
	"testing"
)

type manifestTestSink struct {
	active           bool
	commits, rejects uint64
}

func (s *manifestTestSink) BeginDocument(context.Context, uint64) error {
	if s.active {
		return ErrManifestCorrupt
	}
	s.active = true
	return nil
}
func (s *manifestTestSink) Field(context.Context, uint32, uint64, []byte, bool) error {
	if !s.active {
		return ErrManifestCorrupt
	}
	return nil
}
func (s *manifestTestSink) CommitDocument(context.Context, uint64) error {
	if !s.active {
		return ErrManifestCorrupt
	}
	s.active = false
	s.commits++
	return nil
}
func (s *manifestTestSink) RejectDocument(context.Context, uint64, error) error {
	s.active = false
	s.rejects++
	return nil
}

func manifestTestBytes(t testing.TB) []byte {
	t.Helper()
	ctx := context.Background()
	backend := &walBytes{}
	w, err := CreateManifest(ctx, backend, ManifestHeader{Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(1); id <= 2; id++ {
		if err = w.BeginDocument(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err = w.WriteFieldBytes(ctx, 1, []byte("reference")); err != nil {
			t.Fatal(err)
		}
		if err = w.CommitDocument(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = w.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	return backend.data
}
func TestManifestEveryTailCutPreservesCompleteDocumentPrefix(t *testing.T) {
	all := manifestTestBytes(t)
	firstEnd := manifestHeaderBytes + 3*manifestPageBytes
	secondEnd := manifestHeaderBytes + 6*manifestPageBytes
	for cut := firstEnd; cut < len(all); cut++ {
		sink := &manifestTestSink{}
		result, err := ReadManifest(context.Background(), &walBytes{data: all[:cut]}, sink)
		want := uint64(1)
		if cut >= secondEnd {
			want = 2
		}
		if err == nil || result.Complete || result.Committed != want || sink.commits != want || sink.active {
			t.Fatal(cut, result, err, sink)
		}
	}
}
func FuzzManifestReaderNeverWritesOrRetainsIncompleteDraft(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte("UESM"))
	f.Add(manifestTestBytes(f))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4<<20 {
			t.Skip("бюджет только fuzz harness")
		}
		before := sha256.Sum256(data)
		backend := &walBytes{data: data}
		sink := &manifestTestSink{}
		result, _ := ReadManifest(context.Background(), backend, sink)
		if sink.active || result.Committed != sink.commits || sha256.Sum256(backend.data) != before {
			t.Fatal("неполный draft/изменение manifest")
		}
	})
}
