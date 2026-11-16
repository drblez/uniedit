//go:build linux || darwin

package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOrdinarySaveNeedsNoWriteAccessToParent(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "редактируемый.txt")
	if err := os.WriteFile(path, []byte("исходный"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	ordinarySaveText(t, path, []byte("изменённый"))
}
