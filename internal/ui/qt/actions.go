package qt

import (
	"encoding/binary"
	"math"
)

// ViewSnapshot содержит только локальные UTF-8 позиции одной native проекции.
// Anchor/Caret — концы ориентированного выделения, Viewport — начало видимой
// строки, XOffset — горизонтальная прокрутка в pixels. Перевод к root выполняет Go.
type ViewSnapshot struct {
	Anchor, Caret, Viewport, XOffset uint64
	// Serial отличает пользовательское выделение от выставленного Go clamp.
	Serial uint64
}

// DecodeViewSnapshot читает снимок из Action/ACK и всегда освобождает owned
// event.Payload, в том числе при ошибке. Возвращает четыре позиции либо Invalid;
// соответствие ревизии/окну и границам Unicode дополнительно проверяет caller.
func DecodeViewSnapshot(event Event) (ViewSnapshot, error) {
	if event.Payload == 0 {
		return ViewSnapshot{}, &Error{Status: Invalid}
	}
	data, err := ReadPayload(event.Payload, 0, 32)
	freeError := FreePayload(event.Payload)
	if err != nil {
		return ViewSnapshot{}, err
	}
	if freeError != nil {
		return ViewSnapshot{}, freeError
	}
	if len(data) != 32 || event.Status != OK || event.View == 0 || event.DocumentID == 0 || event.Revision == 0 || event.WindowGeneration == 0 {
		return ViewSnapshot{}, &Error{Status: Invalid}
	}
	snapshot := ViewSnapshot{Anchor: binary.LittleEndian.Uint64(data), Caret: binary.LittleEndian.Uint64(data[8:]), Viewport: binary.LittleEndian.Uint64(data[16:]), XOffset: binary.LittleEndian.Uint64(data[24:]), Serial: event.RequestID}
	if event.Kind == Acknowledged {
		snapshot.Serial = event.Arg0
	}
	if snapshot.Anchor > math.MaxInt64 || snapshot.Caret > math.MaxInt64 || snapshot.Viewport > math.MaxInt64 || snapshot.XOffset > math.MaxInt32 {
		return ViewSnapshot{}, &Error{Status: Invalid}
	}
	return snapshot, nil
}
