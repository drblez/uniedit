package update

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMain позволяет копии тестового exe подтвердить, что CreateProcess запустил её.
func TestMain(m *testing.M) {
	if marker := os.Getenv("UNIEDIT_TEST_INSTALLER_MARKER"); marker != "" {
		if err := os.WriteFile(marker, []byte("started"), 0600); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestInstallerStartsOnlyVerifiedExecutable(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := createInstallerDir()
	if err != nil {
		t.Fatal(err)
	}
	installer := &Installer{dir: dir, path: filepath.Join(dir, "setup.exe"), candidate: Candidate{size: int64(len(content))}}
	t.Cleanup(func() {
		var err error
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if err = installer.Discard(); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error(err)
	})
	if err = os.WriteFile(installer.path, content, 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "setup-started")
	t.Setenv("UNIEDIT_TEST_INSTALLER_MARKER", marker)
	if err = installer.Start(); err == nil {
		t.Fatal("установщик с неверным SHA-256 запущен")
	}
	if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("непроверенный процесс создал результат: %v", err)
	}
	installer.candidate.digest = sha256.Sum256(content)
	if err = installer.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if got, err := os.ReadFile(marker); err == nil && string(got) == "started" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("процесс установщика не создал контрольный файл")
}
