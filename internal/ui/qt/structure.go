package qt

import (
	"encoding/json"
	"strconv"
)

// StructureRequest содержит только node/ordinal и точную версию lazy панели.
type StructureRequest struct {
	// Document/Revision/Generation — opaque binding, Node — cache offset либо XPath ordinal bit63.
	Document, Revision, Generation, Node uint64
	// Action: 1 children, 2 navigate, 3 copy path/value, 4 cursor→tree, 5 return tree.
	Action, First uint64
}

// DecodeStructureRequest проверяет numeric event без пользовательских bytes.
// event заимствован, payload запрещён. Возвращает request либо protocol error.
func DecodeStructureRequest(event Event) (StructureRequest, error) {
	if event.Kind != StructureEvent || event.Status != OK || event.Payload != 0 || event.View != 0 || event.DocumentID == 0 || event.Revision == 0 || event.WindowGeneration == 0 || event.Arg0 < 1 || event.Arg0 > 5 {
		return StructureRequest{}, &Error{Status: Invalid}
	}
	return StructureRequest{Document: event.DocumentID, Revision: event.Revision, Generation: event.WindowGeneration, Node: event.RequestID, Action: event.Arg0, First: event.Arg1}, nil
}

// StructureRow — один bounded native preview с uint64 строками JSON.
type StructureRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Children bool   `json:"children"`
}

// StructureState описывает только одну текущую страницу; полного DOM в Qt нет.
type StructureState struct {
	Document   string         `json:"document"`
	Root       string         `json:"root"`
	Revision   string         `json:"revision"`
	Generation string         `json:"generation"`
	Parent     string         `json:"parent"`
	Up         string         `json:"up"`
	First      string         `json:"first"`
	Total      string         `json:"total"`
	Title      string         `json:"title"`
	Status     string         `json:"status"`
	Rows       []StructureRow `json:"rows"`
}

// Payload кодирует bounded страницу (≤128 rows), все ID передаются точно строками.
// s не изменяется; возвращает owned JSON≤transport frame либо ошибку схемы.
func (s StructureState) Payload() ([]byte, error) {
	if len(s.Rows) > 128 {
		return nil, &Error{Status: Invalid}
	}
	for _, value := range []string{s.Document, s.Root, s.Revision, s.Generation, s.Parent, s.Up, s.First, s.Total} {
		if _, err := strconv.ParseUint(value, 10, 64); err != nil {
			return nil, &Error{Status: Invalid}
		}
	}
	data, err := json.Marshal(s)
	if err != nil || len(data) > MaxPayloadBytes {
		return nil, &Error{Status: Invalid}
	}
	return data, nil
}
