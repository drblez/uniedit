package view

import (
	"bytes"
	"context"
	"errors"
	"math"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestNormalizedNavigationUsesExactUint64 проверяет endpoints/монотонность
// за пределами double/Qt int, без переполнения произведения size*scale.
func TestNormalizedNavigationUsesExactUint64(t *testing.T) {
	for _, size := range []uint64{0, 1, 1 << 30, 4 << 30, 1 << 54, math.MaxInt64} {
		previous := uint64(0)
		for n := uint64(0); n <= NavigationScale; n += 1000 {
			offset, err := OffsetFromNormalized(size, n)
			if err != nil || offset < previous || offset > size {
				t.Fatal(size, n, offset, err)
			}
			previous = offset
			if n == NavigationScale && offset != size {
				t.Fatal("end", size, offset)
			}
		}
		if n, err := NormalizeOffset(size, size); err != nil || size > 0 && n != NavigationScale {
			t.Fatal(size, n, err)
		}
	}
}

// navigationFixture кодирует независимый небольшой oracle всех кодировок.
func navigationFixture(t *testing.T, encoding document.Encoding, text string) *FileNavigator {
	t.Helper()
	format := document.Format{Encoding: encoding, BOM: encoding == document.UTF16LE || encoding == document.UTF16BE, InsertionEOL: document.LF}
	encoder, err := source.NewEncoder(encoding, format.BOM)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if err = encoder.Feed(t.Context(), []byte(text), true, func(data []byte) error { _, err := raw.Write(data); return err }); err != nil {
		t.Fatal(err)
	}
	version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: uint64(raw.Len())}
	index, err := source.NewSparseIndex(source.AnchorOrigin{SourceVersion: version}, 4096)
	if err != nil {
		t.Fatal(err)
	}
	return &FileNavigator{Reader: projectionBytes(raw.Bytes()), Version: version, Format: format, RootID: 7, Index: index}
}

// TestFileNavigationOriginalLinesAndScalarEdges проверяет CRLF/CR/LF/BOM,
// отсутствие готового индекса, строку EOF и Home/End/character без split rune.
func TestFileNavigationOriginalLinesAndScalarEdges(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		first := "я"
		if encoding == document.CP1252 {
			first = "é"
		}
		n := navigationFixture(t, encoding, first+"A\r\nB\rC\n")
		unit := uint64(1)
		if encoding == document.UTF16LE || encoding == document.UTF16BE {
			unit = 2
		}
		firstBytes := unit
		if encoding == document.UTF8 {
			firstBytes = 2
		}
		line2 := firstBytes + 3*unit
		for _, test := range []struct{ line, offset uint64 }{{1, 0}, {2, line2}, {3, line2 + 2*unit}, {4, line2 + 4*unit}} {
			position, err := n.LocateLine(t.Context(), test.line, nil)
			if err != nil || position.RootID != 7 || position.PieceID != 1 || position.Offset != test.offset {
				t.Fatal(encoding, test, position, err)
			}
		}
		if _, err := n.LocateLine(t.Context(), 5, nil); err == nil {
			t.Fatal("out of file")
		}
		end, err := n.LineEdge(t.Context(), document.DocPosition{RootID: 7, PieceID: 1}, true)
		if err != nil || end.Offset != firstBytes+unit {
			t.Fatal(encoding, end, err)
		}
		start, err := n.LineEdge(t.Context(), document.DocPosition{RootID: 7, PieceID: 1, Offset: line2 + unit}, false)
		if err != nil || start.Offset != line2 {
			t.Fatal(encoding, start, err)
		}
		pos := document.DocPosition{RootID: 7, PieceID: 1}
		pos, err = n.StepScalar(t.Context(), pos, true)
		if err != nil || pos.Offset != firstBytes {
			t.Fatal(encoding, pos, err)
		}
		pos.Offset = firstBytes + unit
		pos, err = n.StepScalar(t.Context(), pos, true)
		if err != nil || pos.Offset != line2 {
			t.Fatal("CRLF split", encoding, pos, err)
		}
		pos, err = n.StepScalar(t.Context(), pos, false)
		if err != nil || pos.Offset != firstBytes+unit {
			t.Fatal("CRLF split backwards", encoding, pos, err)
		}
	}
}

// TestFileNavigatorCancellationDoesNotNeedFullIndex не выдаёт частичную position
// и возвращает управление при Cancel до чтения источника.
func TestFileNavigatorCancellationDoesNotNeedFullIndex(t *testing.T) {
	n := navigationFixture(t, document.UTF8, "a\nb\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := n.LocateLine(ctx, 2, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestFileVerticalMotionRetainsGoalAcrossShortLine проверяет обычную колонку
// с tab и сохранение желаемой позиции после короткой промежуточной строки.
func TestFileVerticalMotionRetainsGoalAcrossShortLine(t *testing.T) {
	n := navigationFixture(t, document.UTF8, "\tABC\nx\n\tXYZ\n")
	p := document.DocPosition{RootID: 7, PieceID: 1, Offset: 3}
	got, goal, err := n.MoveVertical(t.Context(), p, 1, document.Count{})
	if err != nil || got.Offset != 6 || !goal.Known || goal.Value != 10 {
		t.Fatal(got, goal, err)
	}
	got, goal, err = n.MoveVertical(t.Context(), got, 1, goal)
	if err != nil || got.Offset != 10 || goal.Value != 10 {
		t.Fatal(got, goal, err)
	}
	got, _, err = n.MoveVertical(t.Context(), got, -2, goal)
	if err != nil || got != p {
		t.Fatal(got, p, err)
	}
}
