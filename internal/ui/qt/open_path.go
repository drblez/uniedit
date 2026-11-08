package qt

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// DecodeOpenPath потребляет owned payload при любом исходе. Arg1 — producer
// token: следующий путь остаётся у native до подтверждённого OpenPathDone.
func DecodeOpenPath(event Event) (path string, failure error) {
	if event.Payload != 0 {
		defer func() { failure = errors.Join(failure, FreePayload(event.Payload)) }()
	}
	if event.Kind != OpenPathEvent || event.Arg0 != OpenAction || event.Arg1 == 0 || event.RequestID != 0 || event.View != 0 || event.DocumentID != 0 || event.Revision != 0 || event.WindowGeneration != 0 {
		return "", &Error{Status: Invalid}
	}
	if event.Status != OK {
		return "", &Error{Status: event.Status}
	}
	if event.Payload == 0 {
		return "", &Error{Status: Invalid}
	}
	data, err := ReadPayload(event.Payload, 0, MaxPayloadBytes)
	if err != nil {
		return "", err
	}
	if len(data) == 0 || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", &Error{Status: Invalid}
	}
	return string(data), nil
}
