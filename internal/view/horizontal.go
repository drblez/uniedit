package view

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// pageContains проверяет только карту bounded страницы, не полный индекс строк.
func pageContains(page ViewportPage, target document.DocPosition) bool {
	if len(page.WindowMap.Segments) == 0 {
		return target == page.WindowMap.EmptyAnchor
	}
	for _, segment := range page.WindowMap.Segments {
		if !segment.Synthetic && target.PieceID == segment.Range.Start.PieceID && target.Offset >= segment.Range.Start.Offset && target.Offset <= segment.Range.End.Offset {
			return true
		}
	}
	return false
}

// ReadSourceAround загружает bounded фрагменты около глобальной позиции, в том
// числе внутри строки произвольной длины. ctx отменяет чтение; nav закрепляет
// source/version/codec; request задаёт бюджет/ревизию, target — точную границу
// символа, before — желаемый raw контекст слева. Возвращает страницу с target
// либо ошибку; не читает начало строки/файла и не обрезает логический документ.
// Контекст уменьшается при большом числе коротких строк, пока target не помещён.
func ReadSourceAround(ctx context.Context, nav *FileNavigator, request ViewportRequest, target document.DocPosition, before uint64) (ViewportPage, error) {
	bom, size, err := nav.validPosition(ctx, target)
	if err != nil {
		return ViewportPage{}, err
	}
	aligned, err := nav.Align(ctx, target.Offset, true)
	if err != nil {
		return ViewportPage{}, err
	}
	if aligned != target {
		return ViewportPage{}, document.ErrInvalid
	}
	before = min(before, uint64(request.PageBytes)/4, target.Offset)
	for {
		start, err := nav.Align(ctx, target.Offset-before, true)
		if err != nil {
			return ViewportPage{}, err
		}
		request.Start = start
		line := LineReference{Start: start}
		if start.Offset == 0 {
			line.Number = document.Count{Known: true, Value: 1}
		}
		page, err := ReadProjection(ctx, nav.Reader, request, RawProjection{PieceID: 1, FileStart: bom + start.Offset, PieceOffset: start.Offset, Length: size - start.Offset, Encoding: nav.Format.Encoding, OriginalLine: line, ContinuesBefore: start.Offset != 0}, nil)
		if err != nil {
			return ViewportPage{}, err
		}
		if pageContains(page, target) {
			return page, nil
		}
		if before == 0 {
			return ViewportPage{}, ErrPageFull
		}
		before /= 2
	}
}

// ReadRootAround загружает фрагменты около target смешанного immutable root.
// ctx управляет чтением; root/resolver заимствуются до возврата, request задаёт
// binding и peak бюджет, before — желаемый raw контекст слева. Результат содержит
// точную позицию target даже без индекса; text/selection/history не изменяются.
func ReadRootAround(ctx context.Context, root *document.Root, resolver source.PieceResolver, request ViewportRequest, target document.DocPosition, before uint64) (ViewportPage, error) {
	if root == nil || target.RootID != root.ID() {
		return ViewportPage{}, document.ErrInvalid
	}
	offset, err := root.StoredOffsetOf(ctx, target)
	if err != nil {
		return ViewportPage{}, err
	}
	before = min(before, uint64(request.PageBytes)/4, offset)
	for {
		start := offset - before
		var position document.DocPosition
		for attempt := 0; attempt < 5; attempt++ {
			position, err = root.PositionAtStoredOffset(ctx, start)
			if err != nil {
				return ViewportPage{}, err
			}
			if root.Stats().Pieces == 0 {
				break
			}
			piece, e := root.PieceAt(ctx, position)
			if e != nil {
				return ViewportPage{}, e
			}
			err = resolver.WithPiece(ctx, piece, func(store *document.ImmutableStore) error {
				return source.CheckPieceBoundary(ctx, store, piece, position.Offset)
			})
			if err == nil {
				break
			}
			if !errors.Is(err, source.ErrInvalidEncoding) && !errors.Is(err, document.ErrInvalid) {
				return ViewportPage{}, err
			}
			if start == 0 {
				return ViewportPage{}, err
			}
			start--
		}
		if err != nil {
			return ViewportPage{}, err
		}
		request.Start = position
		page, err := ReadRootProjection(ctx, root, resolver, request, LineReference{})
		if err != nil {
			return ViewportPage{}, err
		}
		if pageContains(page, target) {
			return page, nil
		}
		if before == 0 {
			return ViewportPage{}, ErrPageFull
		}
		before /= 2
	}
}
