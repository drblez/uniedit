//go:build windows

package platform

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// windowsReadSource проверяет чтение, readonly metadata и полное закрытие handles.
func windowsReadSource(t *testing.T, path string, raw []byte, writable bool) {
	t.Helper()
	gate := &windowsSaveGate{}
	file, err := OpenLocalSource(t.Context(), gate, path)
	if file != nil {
		defer func() {
			if err := file.Close(context.Background()); err != nil {
				t.Error(err)
			}
			if len(gate.live) != 0 {
				t.Error("handles не закрыты")
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	if m := file.Metadata(); !m.Permissions.Readable || m.Permissions.Writable != writable {
		t.Fatal(m.Permissions)
	}
	b := make([]byte, len(raw))
	n, err := file.ReadAt(t.Context(), b, 0)
	if err != nil || n != len(raw) || !bytes.Equal(b, raw) {
		t.Fatal(n, err, b)
	}
}

// windowsFileDACL задаёт fixture ACL и восстанавливает его до удаления t.TempDir.
func windowsFileDACL(t *testing.T, path, sddl string) {
	t.Helper()
	before, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := before.DACL()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, nil, nil, old, nil); err != nil {
			t.Error(err)
		}
	})
}

// TestWindowsSourceReadOnlyAttribute не требует WRITE доступа для открытия и чтения.
func TestWindowsSourceReadOnlyAttribute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "файл только чтение.log")
	raw := []byte("русский журнал\r\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	windowsReadSource(t, path, raw, true)
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Error(err)
		}
	})
	windowsReadSource(t, path, raw, false)
}

// TestWindowsSourceReadOnlyDACL проверяет реальную NTFS DACL; Wine её не эмулирует.
func TestWindowsSourceReadOnlyDACL(t *testing.T) {
	if os.Getenv("WINEPREFIX") != "" {
		t.Skip("NTFS DACL проверяется нативным Windows CI")
	}
	path := filepath.Join(t.TempDir(), "DACL только чтение.log")
	raw := []byte("journal\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	windowsFileDACL(t, path, "D:P(A;;GR;;;"+user.User.Sid.String()+")")
	if file, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		file.Close()
		t.Fatal("fixture допускает запись")
	}
	windowsReadSource(t, path, raw, false)
}

// TestWindowsSourceWithoutDirectoryListing читает известный путь без FILE_LIST_DIRECTORY.
func TestWindowsSourceWithoutDirectoryListing(t *testing.T) {
	if os.Getenv("WINEPREFIX") != "" {
		t.Skip("NTFS DACL проверяется нативным Windows CI")
	}
	dir := filepath.Join(t.TempDir(), "каталог без списка")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "файл.log")
	raw := []byte("readable\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	windowsFileDACL(t, dir, "D:P(A;;0x00100080;;;"+user.User.Sid.String()+")")
	if _, err := os.ReadDir(dir); err == nil {
		t.Fatal("fixture допускает список")
	}
	windowsReadSource(t, path, raw, true)
}
