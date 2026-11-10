package platform

import "testing"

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
