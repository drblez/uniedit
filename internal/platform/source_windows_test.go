//go:build windows

package platform

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// windowsSourceGate сохраняет точный syscall-исход только для synthetic fixture.
// Production safeError намеренно не раскрывает системный текст пользователю.
type windowsSourceGate struct {
	// windowsSaveGate учитывает permits и физическое закрытие handles fixture.
	windowsSaveGate
	// t принимает только диагностические коды synthetic теста.
	t     *testing.T
	// calls нумерует синхронные вызовы для определения места отказа.
	calls int
}

// Do регистрирует численный native code отказа до safeError, не выводя путь/байты.
func (g *windowsSourceGate) Do(ctx context.Context, call IOCall, action func() error) error {
	g.calls++
	return g.windowsSaveGate.Do(ctx, call, func() error {
		err := action()
		if err != nil {
			var status windows.NTStatus
			var errno windows.Errno
			errors.As(err, &status)
			errors.As(err, &errno)
			g.t.Logf("source syscall=%d kind=%s handle=%d ntstatus=%#x winerror=%d type=%T", g.calls, call.Kind, call.Handle, uint32(status), uintptr(errno), err)
		}
		return err
	})
}

// windowsReadSource проверяет чтение, readonly metadata и полное закрытие handles.
func windowsReadSource(t *testing.T, path string, raw []byte, writable bool) {
	t.Helper()
	gate := &windowsSourceGate{t: t}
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
	// Изменение parent DACL распространяется на непротектированные дочерние
	// ACL. Сначала закрепляем доступ к самому файлу, иначе fixture запретит
	// чтение файла вместо одного лишь перечисления каталога.
	windowsFileDACL(t, path, "D:P(A;;GA;;;"+user.User.Sid.String()+")")
	windowsFileDACL(t, dir, "D:P(A;;0x001000a0;;;"+user.User.Sid.String()+")")
	if _, err := os.ReadDir(dir); err == nil {
		t.Fatal("fixture допускает список")
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, raw) {
		t.Fatal("fixture не допускает прямое чтение", err)
	}
	windowsReadSource(t, path, raw, true)
}
