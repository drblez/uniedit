//go:build integration

package integration_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// TestResultPreviewAndDistantRangeDoNotReadWholeLine проверяет UTF-8 клип и
// прямой доступ к 100001-му диапазону без массива совпадений/полного payload в RAM.
func TestResultPreviewAndDistantRangeDoNotReadWholeLine(t *testing.T) {
	files, raw := resultFiles(t)
	store, err := result.Create(t.Context(), files, resultIdentity())
	if err != nil {
		t.Fatal(err)
	}
	const count = 100001
	text := strings.Repeat("€", count)
	payload, err := store.AppendPayload(t.Context(), func(send func([]byte) error) error {
		for offset := 0; offset < len(text); {
			end := min(len(text), offset+60000)
			if err := send([]byte(text[offset:end])); err != nil {
				return err
			}
			offset = end
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ordinal := uint64(0)
	ranges, err := store.AppendRanges(t.Context(), func() (result.MatchRange, bool, error) {
		if ordinal == count {
			return result.MatchRange{}, false, nil
		}
		start := ordinal * 3
		span := document.DocRange{Start: document.DocPosition{RootID: 1, PieceID: 1, Offset: start}, End: document.DocPosition{RootID: 1, PieceID: 1, Offset: start + 3}}
		hit := result.MatchRange{Revision: 1, Range: span, RawStart: document.Count{Known: true, Value: start}, RawEnd: document.Count{Known: true, Value: start + 3}, UTF8Start: document.Count{Known: true, Value: start}, UTF8End: document.Count{Known: true, Value: start + 3}, RunePosition: document.Count{Known: true, Value: ordinal}}
		ordinal++
		return hit, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	row := result.ResultRow{SourceID: 1, SourceLine: 1, Version: search.SearchVersion{DocumentID: 1, RootID: 1, Revision: 1}, Range: document.DocRange{Start: document.DocPosition{RootID: 1, PieceID: 1}, End: document.DocPosition{RootID: 1, PieceID: 1, Offset: uint64(len(text))}}, PayloadRef: payload, MatchRangesRef: ranges}
	if err = store.CommitBatch(t.Context(), []result.ResultRow{row}); err != nil {
		t.Fatal(err)
	}
	for _, file := range raw {
		file.maxTransfer = 0
		file.readBytes = 0
	}
	preview, err := store.ReadPreview(t.Context(), row)
	if err != nil || !preview.Truncated || len(preview.Text) != 510 || !utf8.Valid(preview.Text) || len(preview.Highlights) != 170 {
		t.Fatal(len(preview.Text), len(preview.Highlights), err)
	}
	if preview.Highlights[169].Start != 507 || preview.Highlights[169].End != 510 {
		t.Fatal(preview.Highlights[169])
	}
	seen := 0
	err = store.ReadRangePage(t.Context(), ranges, 100000, 1, func(hit result.MatchRange) error {
		if hit.RunePosition.Value != 100000 || hit.RawStart.Value != 300000 {
			t.Fatal(hit)
		}
		seen++
		return nil
	})
	if err != nil || seen != 1 {
		t.Fatal(seen, err)
	}
	for _, file := range raw {
		if file.maxTransfer > 256<<10 {
			t.Fatal("неограниченный ReadAt", file.maxTransfer)
		}
		if file.readBytes > 512<<10 {
			t.Fatal("preview прочитал полный большой blob", file.readBytes)
		}
	}
}
