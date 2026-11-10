package qt

import (
	"encoding/binary"
	"math"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ResultsState задаёт metadata одного независимо сохраняемого набора.
type ResultsState struct {
	// ID/Generation/Sequence защищают поздние страницы и повторные запуски.
	ID, Generation, Sequence uint64
	// Rows/Matches/Sources/Skips — uint64 счётчики без полного массива native items.
	Rows, Matches, Sources, Skips uint64
	// Completeness: 1 Queued, 2 Running, 3 Completed, 4 Cancelled, 5 Incomplete, 6 Failed.
	// Actuality: 1 Current, 2 Stale; изменение актуальности не меняет полноту.
	Completeness, Actuality uint8
	// Title — корректный UTF-8 заголовок без NUL.
	Title string
}

// ResultsHighlight адресует UTF-8 bytes в экранном preview, не в исходном файле.
type ResultsHighlight struct {
	// Start/End — полуоткрытые границы единиц проекции UTF-8 (полный символ либо
	// отдельный недопустимый байт), включая пустое совпадение.
	Start, End uint32
}

// ResultsRow содержит одну ограниченную экранную запись виртуальной модели.
type ResultsRow struct {
	// Row — глобальный ordinal с 0; SourceID — opaque ID, Line — исходный номер с 1.
	Row, SourceID, Line uint64
	// Matches учитывает все совпадения, включая находящиеся за preview.
	Matches uint64
	// Source — отображаемое имя буфера/путь, Text — preview ≤512 bytes из байтов
	// проекции строки, включая недопустимые.
	Source string
	Text   []byte
	// Highlights относятся только к Text, Truncated явно показывает скрытый хвост.
	Highlights []ResultsHighlight
	Truncated  bool
}

// ResultsRequest — проверенное действие native панели с opaque identity набора.
type ResultsRequest struct {
	// ID/Generation/Sequence защищают от закрытого/заменённого набора.
	ID, Generation, Sequence uint64
	// Action — Page/Repeat/Close/Navigate; First — глобальный ordinal для Page/Navigate.
	Action uint64
	First  uint64
	// Count относится только Page и находится в диапазоне 1..128.
	Count uint32
	// Match — нулевой ordinal конкретного совпадения строки только для Navigate.
	Match uint64
	// Selected содержит только выбранные строки текущего native окна, в порядке ID.
	// Экспорт всего набора не требует массива; полный дисковый выбор не ограничен окном.
	Selected []uint64
	// RangeCount относится к ExportRange/CopyRange; First — начало полного набора.
	RangeCount uint64
}

// DecodeResultsRequest проверяет event без payload и возвращает действие либо
// ошибку identity/enum/размера. Числа сохраняются точно, QWidget pointers не нужны.
func DecodeResultsRequest(event Event) (ResultsRequest, error) {
	var selected []uint64
	if event.Payload != 0 {
		data, err := ReadPayload(event.Payload, 0, 32769)
		freeErr := FreePayload(event.Payload)
		if err != nil || freeErr != nil || len(data) == 0 || len(data) > 32768 || len(data)%8 != 0 || event.Arg0 != ResultsExportSelectedAction && event.Arg0 != ResultsCopyAction {
			return ResultsRequest{}, &Error{Status: Invalid}
		}
		selected = make([]uint64, len(data)/8)
		for i := range selected {
			selected[i] = binary.LittleEndian.Uint64(data[i*8:])
			if i > 0 && selected[i] <= selected[i-1] {
				return ResultsRequest{}, &Error{Status: Invalid}
			}
		}
	}
	if event.Kind != ResultsEvent || event.Status != OK || event.View != 0 || event.DocumentID == 0 || event.Revision == 0 || event.WindowGeneration == 0 || event.Arg0 < ResultsPageAction || event.Arg0 > ResultsNeighboursAction || event.Arg0 == ResultsExportSelectedAction && len(selected) == 0 {
		return ResultsRequest{}, &Error{Status: Invalid}
	}
	request := ResultsRequest{ID: event.DocumentID, Generation: event.Revision, Sequence: event.WindowGeneration, Action: event.Arg0, First: event.Arg1, Selected: selected}
	if event.Arg0 == ResultsPageAction {
		if event.RequestID == 0 || event.RequestID > 128 {
			return ResultsRequest{}, &Error{Status: Invalid}
		}
		request.Count = uint32(event.RequestID)
	} else if event.Arg0 == ResultsNavigateAction {
		request.Match = event.RequestID
	} else if event.Arg0 == ResultsExportRangeAction || event.Arg0 == ResultsCopyRangeAction {
		if event.RequestID == 0 || event.RequestID > math.MaxUint64-event.Arg1 {
			return ResultsRequest{}, &Error{Status: Invalid}
		}
		request.RangeCount = event.RequestID
	} else if event.Arg0 == ResultsNeighboursAction {
		if event.RequestID != 0 {
			return ResultsRequest{}, &Error{Status: Invalid}
		}
	} else if event.RequestID != 0 || event.Arg1 != 0 {
		return ResultsRequest{}, &Error{Status: Invalid}
	}
	return request, nil
}

// ResultsStatePayload кодирует state в LE schema 1. Возвращает собственные bytes
// либо ошибку enum/UTF-8/размера; uint64 координаты не преобразуются в double.
func ResultsStatePayload(state ResultsState) ([]byte, error) {
	if state.ID == 0 || state.Generation == 0 || state.Sequence == 0 || state.Completeness < 1 || state.Completeness > 6 || state.Completeness == 3 && state.Skips > 0 || state.Actuality < 1 || state.Actuality > 2 || state.Title == "" || !utf8.ValidString(state.Title) || strings.ContainsRune(state.Title, 0) || len(state.Title) > MaxPayloadBytes-64 {
		return nil, &Error{Status: Invalid}
	}
	data := make([]byte, 64, len(state.Title)+64)
	binary.LittleEndian.PutUint16(data[:2], 1)
	data[2], data[3] = state.Completeness, state.Actuality
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(state.Title)))
	for i, value := range []uint64{state.ID, state.Generation, state.Rows, state.Matches, state.Sources, state.Skips, state.Sequence} {
		binary.LittleEndian.PutUint64(data[8+i*8:], value)
	}
	return append(data, state.Title...), nil
}

// ResultsPagePayload кодирует ≤128 последовательных rows с first для state.
// Возвращает собственный transport payload либо ошибку границ/UTF-8/диапазонов/
// размера. Ограничен экранный пакет; Rows набора и число Matches не ограничиваются.
func ResultsPagePayload(state ResultsState, first uint64, rows []ResultsRow) ([]byte, error) {
	if state.ID == 0 || state.Generation == 0 || state.Sequence == 0 || len(rows) > 128 || first > state.Rows || uint64(len(rows)) > state.Rows-first || uint64(len(rows)) > math.MaxUint64-first {
		return nil, &Error{Status: Invalid}
	}
	size := uint64(48)
	for i, row := range rows {
		// Text — байты проекции и может содержать недопустимые байты, которые native
		// показывает блоками xHH, поэтому utf8.Valid к нему не применяется.
		if row.Row != first+uint64(i) || row.SourceID == 0 || row.Line == 0 || row.Matches == 0 || row.Source == "" || !utf8.ValidString(row.Source) || strings.ContainsRune(row.Source, 0) || len(row.Text) > 512 || uint64(len(row.Highlights)) > row.Matches || len(row.Highlights) > utf8.RuneCount(row.Text)+1 {
			return nil, &Error{Status: Invalid}
		}
		previous := uint32(0)
		for _, span := range row.Highlights {
			// Концы диапазона — границы единиц проекции UTF-8: позиция рядом с
			// недопустимым байтом допустима, позиция внутри корректной
			// последовательности нет. utf8.RuneStart отверг бы границу перед
			// байтом продолжения, который сам является недопустимой единицей.
			if span.Start < previous || span.End < span.Start || uint64(span.End) > uint64(len(row.Text)) || source.UnitBoundary(document.UTF8, row.Text, int(span.Start)) != int(span.Start) || source.UnitBoundary(document.UTF8, row.Text, int(span.End)) != int(span.End) {
				return nil, &Error{Status: Invalid}
			}
			previous = span.Start
		}
		added := uint64(48 + len(row.Source) + len(row.Text) + len(row.Highlights)*8)
		if added > MaxPayloadBytes-size {
			return nil, &Error{Status: Resource}
		}
		size += added
	}
	data := make([]byte, 48, int(size))
	binary.LittleEndian.PutUint16(data[:2], 1)
	for i, value := range []uint64{state.ID, state.Generation, state.Sequence, first} {
		binary.LittleEndian.PutUint64(data[8+i*8:], value)
	}
	binary.LittleEndian.PutUint32(data[40:44], uint32(len(rows)))
	for _, row := range rows {
		var header [48]byte
		for i, value := range []uint64{row.Row, row.SourceID, row.Line, row.Matches} {
			binary.LittleEndian.PutUint64(header[i*8:], value)
		}
		binary.LittleEndian.PutUint32(header[32:36], uint32(len(row.Text)))
		binary.LittleEndian.PutUint32(header[36:40], uint32(len(row.Source)))
		binary.LittleEndian.PutUint32(header[40:44], uint32(len(row.Highlights)))
		if row.Truncated {
			header[44] = 1
		}
		data = append(data, header[:]...)
		data = append(data, row.Source...)
		data = append(data, row.Text...)
		for _, span := range row.Highlights {
			data = binary.LittleEndian.AppendUint32(data, span.Start)
			data = binary.LittleEndian.AppendUint32(data, span.End)
		}
	}
	return data, nil
}
