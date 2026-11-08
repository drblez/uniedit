package qt

import "testing"

func TestOpenPathAlwaysConsumesOwnedPayload(t *testing.T) {
	for _, scenario := range []string{"valid", "kind", "binding", "nul", "invalid-utf8", "failed"} {
		t.Run(scenario, func(t *testing.T) {
			bytes := []byte("/tmp/файл.txt")
			if scenario == "nul" {
				bytes = []byte{'x', 0, 'y'}
			}
			if scenario == "invalid-utf8" {
				bytes = []byte{0xff}
			}
			payload, err := NewPayload(bytes)
			if err != nil {
				t.Fatal(err)
			}
			event := Event{Kind: OpenPathEvent, Status: OK, Sequence: 1, Payload: payload, Arg0: OpenAction, Arg1: 9}
			switch scenario {
			case "kind":
				event.Kind = ActionEvent
			case "binding":
				event.DocumentID = 1
			case "failed":
				event.Status = Resource
			}
			path, err := DecodeOpenPath(event)
			if scenario == "valid" {
				if err != nil || path != string(bytes) {
					t.Fatal(path, err)
				}
			} else if err == nil {
				t.Fatal("malformed путь принят")
			}
			if _, err = ReadPayload(payload, 0, 1); !IsStatus(err, StaleHandle) {
				t.Fatal("payload не освобождён", err)
			}
		})
	}
}
