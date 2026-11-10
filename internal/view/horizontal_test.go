package view

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"testing"
)

// TestHorizontalLongLineReadsOnlyTargetWindow проверяет 100 МиБ и 1 ТиБ строку:
// небольшой диапазон I/O вокруг hit вместо чтения строки/создания QString целиком.
func TestHorizontalLongLineReadsOnlyTargetWindow(t *testing.T) {
	for _, size := range []uint64{100 << 20, 1 << 40} {
		reader := &virtualViewportFile{size: size, longLine: true}
		request := testRequest()
		nav := &FileNavigator{Reader: reader, Version: source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: size}, Format: document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, RootID: request.RootID}
		target := request.Start
		target.Offset = size - 2<<20
		page, err := ReadSourceAround(t.Context(), nav, request, target, 16<<10)
		if err != nil || !pageContains(page, target) {
			t.Fatal(size, err)
		}
		if reader.readBytes > uint64(request.PageBytes)+128<<10 || reader.maxRead > 64<<10 || page.Bytes > uint64(request.PageBytes) {
			t.Fatal(reader.readBytes, reader.maxRead, page.Bytes)
		}
		if page.Fragments[0].Range.Start.Offset < target.Offset-16<<10 || !page.Fragments[0].ContinuesBefore {
			t.Fatal("read line prefix")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		calls := reader.calls
		if _, err = ReadSourceAround(ctx, nav, request, target, 0); !errors.Is(err, context.Canceled) || reader.calls != calls {
			t.Fatal("cancel", err)
		}
	}
}

// TestHorizontalContextShrinksForManyShortLines не теряет target, когда metadata
// коротких строк заполняет страницу раньше желаемого левого контекста.
func TestHorizontalContextShrinksForManyShortLines(t *testing.T) {
	nav := navigationFixture(t, document.UTF8, "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n")
	request := testRequest()
	request.RootID = nav.RootID
	request.Start.RootID = nav.RootID
	request.PageBytes = 2048
	target := nav.position(18)
	page, err := ReadSourceAround(t.Context(), nav, request, target, 18)
	if err != nil || !pageContains(page, target) {
		t.Fatal(err, page)
	}
}
