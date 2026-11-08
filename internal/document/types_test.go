package document

import (
	"errors"
	"math"
	"testing"
)

func TestCountDoesNotInventUnknownAggregates(t *testing.T) {
	unknown := Count{}
	if total, err := unknown.Add(Count{Known: true, Value: 4}); err != nil || total.Known || total.Value != 0 {
		t.Fatalf("неизвестный агрегат превратился в известный: %+v, %v", total, err)
	}
	if _, err := (Count{Known: true, Value: math.MaxUint64}).Add(Count{Known: true, Value: 1}); !errors.Is(err, ErrOverflow) {
		t.Fatalf("переполнение не отклонено: %v", err)
	}
	if err := (Count{Value: 1}).Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("скрытое значение неизвестного агрегата допустимо: %v", err)
	}
}

func TestCoordinatesBelongToOneRoot(t *testing.T) {
	valid := DocRange{Start: DocPosition{RootID: 1, PieceID: 2, Offset: 0}, End: DocPosition{RootID: 1, PieceID: 2, Offset: 3}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	invalid := []DocRange{
		{},
		{Start: valid.Start, End: DocPosition{RootID: 9, PieceID: 2, Offset: 3}},
		{Start: valid.End, End: valid.Start},
	}
	for _, value := range invalid {
		if err := value.Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("недопустимый диапазон %+v: %v", value, err)
		}
	}
}

func TestRevisionAndNativeCoordinatesRejectOverflow(t *testing.T) {
	if _, err := Revision(math.MaxUint64).Next(); !errors.Is(err, ErrOverflow) {
		t.Fatalf("переполнение revision: %v", err)
	}
	if value, err := ToNativeOffset(math.MaxInt64); err != nil || value != math.MaxInt64 {
		t.Fatalf("потеря допустимой позиции: %d %v", value, err)
	}
	if _, err := ToNativeOffset(uint64(math.MaxInt64) + 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("переполнение native позиции: %v", err)
	}
}

func TestWindowMapRejectsStaleAndSyntheticInput(t *testing.T) {
	window := WindowMap{RootID: 1, Revision: 4, Generation: 3, Length: 3, Segments: []WindowSegment{{
		LocalStart: 0, LocalEnd: 3,
		Range: DocRange{Start: DocPosition{RootID: 1, PieceID: 2}, End: DocPosition{RootID: 1, PieceID: 2, Offset: 5}},
	}}}
	if err := window.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := window.Segment(1, 5, 3); !errors.Is(err, ErrStale) {
		t.Fatalf("принята другая revision: %v", err)
	}
	segment, err := window.Segment(1, 4, 3)
	if err != nil || segment.Range.End.Offset != 5 {
		t.Fatalf("native UTF-8 смещение ошибочно принято за raw: %+v %v", segment, err)
	}
	window.Segments[0].Synthetic = true
	if _, err := window.Segment(1, 4, 3); !errors.Is(err, ErrSynthetic) {
		t.Fatalf("искусственная экранная строка редактируема: %v", err)
	}
}

func TestEmptyDocumentHasInsertionAnchor(t *testing.T) {
	anchor := DocPosition{RootID: 1, PieceID: 2}
	window := WindowMap{RootID: 1, Revision: 1, Generation: 1, EmptyAnchor: anchor}
	segment, err := window.Segment(0, 1, 1)
	if err != nil || segment.Range.Start != anchor || segment.Range.End != anchor {
		t.Fatalf("нет позиции вставки в пустом документе: %+v %v", segment, err)
	}
}
