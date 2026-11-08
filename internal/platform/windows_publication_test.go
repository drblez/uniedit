package platform

import (
	"encoding/binary"
	"errors"
	"testing"
)

func TestWindowsReplaceDocumentedPartialOutcomesKeepUncertainty(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		result WindowsReplaceResult
		want   SavePublication
	}{
		{"denied-before-call", WindowsReplaceResult{}, SaveNotPublished},
		{"invalid-unattempted-result", WindowsReplaceResult{Returned: true, Code: 1177}, SavePublicationUnknown},
		{"lost-answer", WindowsReplaceResult{Attempted: true}, SavePublicationUnknown},
		{"success", WindowsReplaceResult{Attempted: true, Returned: true, Succeeded: true, BackupSpecified: true}, SavePublished},
		{"1175", WindowsReplaceResult{Attempted: true, Returned: true, Code: 1175, BackupSpecified: true}, SaveNotPublished},
		{"1176-with-backup", WindowsReplaceResult{Attempted: true, Returned: true, Code: 1176, BackupSpecified: true}, SaveNotPublished},
		{"1176-without-backup", WindowsReplaceResult{Attempted: true, Returned: true, Code: 1176}, SavePublicationUnknown},
		{"1177", WindowsReplaceResult{Attempted: true, Returned: true, Code: 1177, BackupSpecified: true}, SavePublicationUnknown},
		{"acl-denied", WindowsReplaceResult{Attempted: true, Returned: true, Code: 5, BackupSpecified: true}, SaveNotPublished},
		{"missing-last-error", WindowsReplaceResult{Attempted: true, Returned: true, BackupSpecified: true}, SavePublicationUnknown},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if got := scenario.result.Publication(); got != scenario.want {
				t.Fatal(got, scenario.want)
			}
		})
	}
}

func TestWindowsStreamProfileRejectsADSAndInconsistentMetadata(t *testing.T) {
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[4:8], 14)
	binary.LittleEndian.PutUint64(data[8:16], 123)
	for i, value := range []uint16{':', ':', '$', 'D', 'A', 'T', 'A'} {
		binary.LittleEndian.PutUint16(data[24+2*i:26+2*i], value)
	}
	if err := windowsSingleDataStream(data, 123); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"short", "more-streams", "name", "length", "size"} {
		t.Run(scenario, func(t *testing.T) {
			bad := append([]byte(nil), data...)
			expected := ErrSaveAsRequired
			switch scenario {
			case "short":
				bad = bad[:37]
			case "more-streams":
				bad[0] = 48
			case "name":
				bad[24] = 'x'
			case "length":
				bad[4] = 12
			case "size":
				bad[8] = 124
				expected = ErrSaveConflict
			}
			if err := windowsSingleDataStream(bad, 123); !errors.Is(err, expected) {
				t.Fatal(err)
			}
		})
	}
}
