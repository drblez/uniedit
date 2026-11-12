//go:build windows

package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// TestWindowsSaveProfileProbe сравнивает исходный и явно заданный owner одного
// fixture на Windows runner. t получает SID/атрибуты и точный этап отказа;
// тест ничего не меняет вне собственного временного каталога.
func TestWindowsSaveProfileProbe(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, setOwner := range []bool{false, true} {
		name := "default-owner"
		if setOwner {
			name = "explicit-user-owner"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "original.txt")
			raw := []byte("original\r\n")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if setOwner {
				if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
					windows.OWNER_SECURITY_INFORMATION, user.User.Sid, nil, nil, nil); err != nil {
					t.Fatal("set fixture owner", err)
				}
			}
			sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
			if err != nil {
				t.Fatal(err)
			}
			owner, _, err := sd.Owner()
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("user SID=%s; file owner SID=%s; equal=%v", user.User.Sid.String(), owner.String(), owner.Equals(user.User.Sid))
			gate := &windowsSaveGate{}
			expected := windowsExpected(t, gate, path, raw)
			b, _ := windowsTestSave(t, path, 151, gate)
			original, err := b.open(ctx, filepath.Base(path), ReadOnly, false)
			if err != nil {
				t.Fatal(err)
			}
			info, err := b.info(ctx, original)
			t.Logf("file info: links=%d attrs=%#x profile_error=%v", info.NumberOfLinks, info.FileAttributes, err)
			if err != nil {
				t.Fatal(err)
			}
			_, metadataError := b.metadata(ctx, original, info)
			t.Logf("metadata check: %v", metadataError)
			candidate, err := b.CreateTemp(ctx)
			if err != nil {
				t.Fatal("create temp", err)
			}
			if _, err := candidate.WriteAt(ctx, []byte("new\r\n"), 0); err != nil {
				t.Fatal(err)
			}
			if err := candidate.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if err := candidate.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err := b.RecordStage(ctx, SavePrepared); err != nil {
				t.Fatal(err)
			}
			err = b.CheckDestination(ctx, SaveOptions{Existing: true, Expected: expected})
			t.Logf("CheckDestination: %v", err)
			if setOwner {
				if err != nil || metadataError != nil {
					t.Fatal("explicit owner did not resolve the profile failure", err, metadataError)
				}
			} else if !owner.Equals(user.User.Sid) && (!errors.Is(err, ErrSaveAsRequired) || !errors.Is(metadataError, ErrSaveAsRequired)) {
				t.Fatal("unexpected non-owner profile outcome", err, metadataError)
			}
		})
	}
}
