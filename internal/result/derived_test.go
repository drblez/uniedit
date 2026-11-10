package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"reflect"
	"strings"
	"testing"
)

// TestDerivedNeighboursVersionFence не позволяет выдать новый текст за старую версию.
func TestDerivedNeighboursVersionFence(t *testing.T) {
	row := ResultRow{SourceID: 7, SourceLine: 5, Version: search.SearchVersion{DocumentID: 1, RootID: 3, Revision: 2}}
	calls := 0
	provider := func(ctx context.Context, r ResultRow, before, after uint64, emit func(ContextLine) error) error {
		calls++
		return emit(ContextLine{Line: 4, Version: r.Version, Text: []byte("old")})
	}
	got, err := Neighbours(t.Context(), row, 1, 1, provider)
	if err != nil || len(got) != 1 || got[0].Line != 4 || calls != 1 {
		t.Fatal(got, err, calls)
	}
	bad := func(ctx context.Context, r ResultRow, b, a uint64, emit func(ContextLine) error) error {
		v := r.Version
		v.Revision++
		return emit(ContextLine{Line: 4, Version: v, Text: []byte("new")})
	}
	if _, err = Neighbours(t.Context(), row, 1, 1, bad); !errors.Is(err, ErrStaleContext) {
		t.Fatal(err)
	}
}

// derivedMemory — только синтетический backend контракта, без source filesystem.
type derivedMemory struct{ data []byte }

func (b *derivedMemory) Size(context.Context) (uint64, error) { return uint64(len(b.data)), nil }
func (b *derivedMemory) ReadAt(_ context.Context, p []byte, offset int64) (int, error) {
	return bytes.NewReader(b.data).ReadAt(p, offset)
}
func (b *derivedMemory) WriteAt(_ context.Context, p []byte, offset int64) (int, error) {
	end := int(offset) + len(p)
	if end > len(b.data) {
		b.data = append(b.data, make([]byte, end-len(b.data))...)
	}
	copy(b.data[int(offset):], p)
	return len(p), nil
}
func (b *derivedMemory) Sync(context.Context) error { return nil }

// TestDerivedFilterUsesFullImmutableRows подтверждает, что текст за preview
// фильтруется в store; исходные данные/номер/версия/Boundary не изменяются.
func TestDerivedFilterUsesFullImmutableRows(t *testing.T) {
	files := Backends{Metadata: &derivedMemory{}, Payload: &derivedMemory{}, Index: &derivedMemory{}}
	id := Identity{SetID: 1, Generation: 2, QuerySHA256: sha256.Sum256([]byte("synthetic"))}
	store, err := Create(t.Context(), files, id)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("x", 600) + "needle"
	ref, err := store.AppendBytes(t.Context(), []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	span := document.DocRange{Start: document.DocPosition{RootID: 3, PieceID: 1, Offset: 600}, End: document.DocPosition{RootID: 3, PieceID: 1, Offset: 606}}
	w, err := store.StartRanges(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Append(t.Context(), MatchRange{Revision: 2, Range: span}); err != nil {
		t.Fatal(err)
	}
	ranges, err := w.Finish(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	row := ResultRow{SourceID: 1, SourceLine: 17, Version: search.SearchVersion{DocumentID: 4, RootID: 3, Revision: 2}, Range: document.DocRange{Start: document.DocPosition{RootID: 3, PieceID: 1}, End: span.End}, PayloadRef: ref, MatchRangesRef: ranges}
	if err = store.CommitBatch(t.Context(), []ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	boundary := store.Boundary()
	before := append([]byte(nil), files.Payload.(*derivedMemory).data...)
	readonly, err := OpenAtBoundary(t.Context(), files, id, boundary.IndexBytes, boundary.Rows)
	if err != nil {
		t.Fatal(err)
	}
	view := DerivedView{Store: readonly, Boundary: boundary, Pattern: "needle", Admission: func(context.Context, uint64) (func(), error) { return func() {}, nil }}
	calls := 0
	rows, matches, err := view.Scan(t.Context(), func(ordinal uint64, got ResultRow) error {
		calls++
		if ordinal != 0 || !reflect.DeepEqual(got, row) {
			t.Fatal(ordinal, got)
		}
		return nil
	})
	if err != nil || rows != 1 || matches != 1 || calls != 1 || !bytes.Equal(before, files.Payload.(*derivedMemory).data) || store.Boundary() != boundary {
		t.Fatal(rows, matches, calls, err)
	}
	view.Admission = func(context.Context, uint64) (func(), error) { return nil, ErrFailed }
	if _, _, err = view.Scan(t.Context(), func(uint64, ResultRow) error { t.Fatal("partial callback after denial"); return nil }); !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
}
