package app

import (
	"context"
	"encoding/binary"
	"errors"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// MapUTF8Range переводит глобальные UTF-8 offsets start/end текущего root в
// DocRange той же ревизии. ctx управляет файловым fallback и отменой; диапазон
// исключает end. Известные aggregates дают O(log P), иначе используется потоковый
// проход без полного индекса. Ошибка середины символа/stale возвращается без правки.
func (e *Editor) MapUTF8Range(ctx context.Context, start, end uint64) (document.DocRange, error) {
	if e == nil || ctx == nil || start > end {
		return document.DocRange{}, ErrInvalid
	}
	p, err := document.NewProvenance(e.Root)
	if err != nil {
		return document.DocRange{}, err
	}
	endpoint := func(offset uint64) (document.DocPosition, error) {
		position, within, err := e.Root.PieceAtUTF8Offset(ctx, offset)
		if err != nil {
			return document.DocPosition{}, err
		}
		if e.Root.Stats().Pieces == 0 {
			return position, nil
		}
		piece, err := e.Root.PieceAt(ctx, position)
		if err != nil {
			return document.DocPosition{}, err
		}
		// Начало piece уже является строгой границей его codec. Для UTF-8
		// достаточно проверить одну границу, без повторного открытия store для
		// начала/конца всего остатка piece при каждом нажатии.
		if within == 0 {
			return position, nil
		}
		if piece.Encoding == document.UTF8 {
			position.Offset = within
			return position, e.boundary(ctx, piece, within)
		}
		if piece.UTF8Bytes.Known && within == piece.UTF8Bytes.Value {
			position.Offset = piece.Length
			return position, nil
		}
		last := position
		last.Offset = piece.Length
		mapped, err := source.MapRootUTF8Range(ctx, p, document.DocRange{Start: position, End: last}, e.Resolver(), within, within)
		return mapped.Start, err
	}
	a, err := endpoint(start)
	if err == nil {
		var b document.DocPosition
		b, err = endpoint(end)
		if err == nil {
			return document.DocRange{Start: a, End: b}, nil
		}
	}
	if !errors.Is(err, document.ErrUnknownAggregate) {
		return document.DocRange{}, err
	}
	whole, err := p.WholeRange(ctx)
	if err != nil {
		return document.DocRange{}, err
	}
	return source.MapRootUTF8Range(ctx, p, whole, e.Resolver(), start, end)
}

// UTF8Length возвращает полный размер UTF-8 проекции без BOM. ctx ограничивает
// необходимое чтение неизвестных aggregates. Память ограничена рабочей порцией;
// ошибки чтения/переполнения возвращаются без материализации полного текста.
func (e *Editor) UTF8Length(ctx context.Context) (uint64, error) {
	if count := e.Root.Stats().UTF8Bytes; count.Known {
		return count.Value, nil
	}
	whole, err := e.WholeRange(ctx)
	if err != nil {
		return 0, err
	}
	var length uint64
	err = e.StreamUTF8(ctx, whole, func(data []byte) error {
		var err error
		length, err = document.Add64(length, uint64(len(data)))
		return err
	})
	if err != nil {
		return 0, err
	}
	return length, nil
}

// SelectAll сохраняет выделение всего root в логическом View. ctx управляет
// чтением двух крайних pieces. Возвращает их DocRange либо ошибку; текст, dirty
// и история не меняются, даже когда native окно содержит лишь часть выделения.
func (e *Editor) SelectAll(ctx context.Context) (document.DocRange, error) {
	span, err := e.WholeRange(ctx)
	if err != nil {
		return document.DocRange{}, err
	}
	state := e.View.Snapshot()
	expected := state.Revision
	state.Selection = view.Selection{Active: true, Range: span}
	state.Cursor = span.End
	return span, e.View.Apply(expected, state)
}

// viewAfterEdit переводит прежний viewport и caret через raw splice. Расчёт
// использует O(log P) дерево, не старые native offsets и не массив всех pieces.
func (e *Editor) viewAfterEdit(ctx context.Context, before *document.Root, span document.DocRange, insertBytes uint64) error {
	state := e.View.Snapshot()
	start, err := before.StoredOffsetOf(ctx, span.Start)
	if err != nil {
		return err
	}
	end, err := before.StoredOffsetOf(ctx, span.End)
	if err != nil {
		return err
	}
	viewport, err := before.StoredOffsetOf(ctx, state.Viewport)
	if err != nil {
		return err
	}
	if viewport >= end {
		viewport = viewport - (end - start) + insertBytes
	} else if viewport > start {
		viewport = start
	}
	caret, err := document.Add64(start, insertBytes)
	if err != nil {
		return err
	}
	state.Cursor, err = e.positionBeforeBoundary(ctx, caret)
	if err != nil {
		return err
	}
	state.Viewport, err = e.positionBeforeBoundary(ctx, viewport)
	if err != nil {
		return err
	}
	state.RootID = e.Root.ID()
	state.Revision = e.Document.Snapshot().Revision
	state.Selection = view.Selection{}
	return e.View.Apply(e.View.Snapshot().Revision, state)
}

// positionBeforeBoundary отступает не более одной Unicode code point при
// переносе viewport в другой root; произвольный raw offset не выдаётся за символ.
func (e *Editor) positionBeforeBoundary(ctx context.Context, offset uint64) (document.DocPosition, error) {
	offset = min(offset, e.Root.Stats().StoredBytes)
	for attempt := uint64(0); attempt < 5; attempt++ {
		position, err := e.Root.PositionAtStoredOffset(ctx, offset)
		if err != nil {
			return document.DocPosition{}, err
		}
		if e.Root.Stats().Pieces == 0 {
			return position, nil
		}
		piece, err := e.Root.PieceAt(ctx, position)
		if err != nil {
			return document.DocPosition{}, err
		}
		err = e.boundary(ctx, piece, position.Offset)
		if err != nil && !errors.Is(err, source.ErrInvalidEncoding) && !errors.Is(err, document.ErrInvalid) {
			return document.DocPosition{}, err
		}
		// CheckPieceBoundary не видит единицу, разрезанную стыком кусков, поэтому
		// с такого стыка позиция тоже отступает.
		inside := false
		if err == nil && (position.Offset == 0 || position.Offset == piece.Length) {
			if inside, err = e.seamInside(ctx, offset); err != nil {
				return document.DocPosition{}, err
			}
		}
		if err == nil && !inside {
			return position, nil
		}
		if offset == 0 {
			break
		}
		offset--
	}
	return document.DocPosition{}, source.ErrInvalidEncoding
}

// seamInside сообщает, что stored offset лежит внутри корректной единицы, части
// которой после удаления оказались в соседних кусках: последовательности UTF-8
// (куски E2|82 AC) или суррогатной пары UTF-16 (D800|DFFF). Окно не больше
// 6 байтов читается через стык кусков.
func (e *Editor) seamInside(ctx context.Context, offset uint64) (bool, error) {
	encoding := e.Root.Format().Encoding
	stored := e.Root.Stats().StoredBytes
	// Край всего документа не может находиться внутри единицы. В частности,
	// viewport=0 не требует открытия raw store после каждой вставки.
	if offset == 0 || offset == stored {
		return false, ctx.Err()
	}
	var before, after uint64
	switch encoding {
	case document.UTF8:
		before, after = min(3, offset), min(3, stored-offset)
	case document.UTF16LE, document.UTF16BE:
		if offset < 2 || stored-offset < 2 {
			return false, nil
		}
		before, after = 2, 2
	default:
		return false, nil
	}
	var window [6]byte
	data := window[:before+after]
	if _, err := (source.RootRawReader{Root: e.Root, Resolver: e.Resolver()}).ReadAt(ctx, data, int64(offset-before)); err != nil {
		return false, err
	}
	if encoding == document.UTF8 {
		return source.UnitBoundary(document.UTF8, data, int(before)) != int(before), nil
	}
	var order binary.ByteOrder = binary.LittleEndian
	if encoding == document.UTF16BE {
		order = binary.BigEndian
	}
	high, low := order.Uint16(data[:2]), order.Uint16(data[2:])
	return high >= 0xd800 && high <= 0xdbff && low >= 0xdc00 && low <= 0xdfff, nil
}

// viewAfterHistory сохраняет доступную логическую позицию после смены root;
// исчезнувшая часть диапазона зажимается к EOF, native история не используется.
func (e *Editor) viewAfterHistory(ctx context.Context, before *document.Root) error {
	state := e.View.Snapshot()
	expected := state.Revision
	caret, err := before.StoredOffsetOf(ctx, state.Cursor)
	if err != nil {
		return err
	}
	viewport, err := before.StoredOffsetOf(ctx, state.Viewport)
	if err != nil {
		return err
	}
	state.Cursor, err = e.positionBeforeBoundary(ctx, caret)
	if err != nil {
		return err
	}
	state.Viewport, err = e.positionBeforeBoundary(ctx, viewport)
	if err != nil {
		return err
	}
	state.RootID = e.Root.ID()
	state.Revision = e.Document.Snapshot().Revision
	state.Selection = view.Selection{}
	return e.View.Apply(expected, state)
}

// storedUpperUTF8 — безопасная верхняя оценка текстовых bytes для resource
// admission, когда точный decoded aggregate неизвестен; overflow не маскируется.
func (e *Editor) storedUpperUTF8() (uint64, error) {
	if count := e.Root.Stats().UTF8Bytes; count.Known {
		return count.Value, nil
	}
	if e.Root.Stats().StoredBytes > math.MaxUint64/4 {
		return 0, document.ErrOverflow
	}
	return e.Root.Stats().StoredBytes * 4, nil
}
