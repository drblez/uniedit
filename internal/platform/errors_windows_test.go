//go:build windows

package platform

import (
	"testing"

	"golang.org/x/sys/windows"
)

// TestClassifyErrorRecognizesNTNotFound проверяет, что отсутствие имени из
// NtCreateFile классифицируется как NotFound, а не IOFailure.
func TestClassifyErrorRecognizesNTNotFound(t *testing.T) {
	for _, status := range []windows.NTStatus{windows.STATUS_OBJECT_NAME_NOT_FOUND, windows.STATUS_OBJECT_PATH_NOT_FOUND} {
		if code := ClassifyError(safeError(status)); code != "NotFound" {
			t.Fatal(status, code)
		}
	}
	if code := ClassifyError(safeError(windows.STATUS_ACCESS_DENIED)); code == "NotFound" {
		t.Fatal("отказ доступа принят за отсутствие", code)
	}
}
