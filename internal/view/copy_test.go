package view

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"testing"
	"unicode/utf8"
)

// TestCopyCompleteRangeBeyondFormerCutoff читает 17 МиБ за пределами экрана,
// не материализует файл/clipboard; каждый chunk целый, суммарная длина точна.
func TestCopyCompleteRangeBeyondFormerCutoff(t *testing.T) {
	size := uint64(17<<20) + 123
	reader := &virtualViewportFile{size: size, longLine: true}
	nav := navigationFixture(t, document.UTF8, "a")
	nav.Reader = reader
	nav.Version.Size = size
	span := document.DocRange{Start: nav.position(7), End: nav.position(size - 3)}
	stream := CopyStream(func(ctx context.Context, emit func([]byte) error) error {
		return StreamSourceSelection(ctx, nav, span, emit)
	})
	var total uint64
	if err := stream(t.Context(), func(data []byte) error {
		if len(data) > 64<<10 || !utf8.Valid(data) {
			t.Fatal("chunk")
		}
		total += uint64(len(data))
		return nil
	}); err != nil || total != size-10 {
		t.Fatal(total, err)
	}
	measured, err := MeasureCopy(t.Context(), stream)
	if err != nil || measured != total {
		t.Fatal(measured, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := reader.calls
	if _, err = MeasureCopy(ctx, stream); !errors.Is(err, context.Canceled) || reader.calls != before {
		t.Fatal(err)
	}
}

// TestCopyAllCodecsMatchesIndependentText проверяет BOM/суррогаты и оба конца
// selection без нормализации исходных CRLF, включая смену chunks у scalar.
func TestCopyAllCodecsMatchesIndependentText(t *testing.T) {
	for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.UTF16BE, document.CP1251, document.CP1252, document.KOI8R, document.CP866} {
		text := "a\r\nb\rc\n"
		nav := navigationFixture(t, encoding, text)
		bom, _, err := nav.bounds()
		if err != nil {
			t.Fatal(err)
		}
		span := document.DocRange{Start: nav.position(0), End: nav.position(nav.Version.Size - bom)}
		var actual string
		if err = StreamSourceSelection(t.Context(), nav, span, func(data []byte) error { actual += string(data); return nil }); err != nil || actual != text {
			t.Fatal(encoding, actual, err)
		}
	}
}
