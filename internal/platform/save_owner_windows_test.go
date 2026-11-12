//go:build windows

package platform

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// windowsTestOwner возвращает независимую копию фактического owner fixture.
func windowsTestOwner(t *testing.T, path string) *windows.SID {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		t.Fatal("нет владельца fixture", err)
	}
	copy, err := owner.Copy()
	if err != nil {
		t.Fatal(err)
	}
	return copy
}

// windowsTestDACL сравнивает записи доступа и защиту наследования, исключая
// служебные auto-inherit flags, которые Windows вправе пересчитать при замене.
func windowsTestDACL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	text := sd.String()
	if text == "" {
		t.Fatal("нет SDDL для DACL fixture")
	}
	if start := strings.IndexByte(text, '('); start >= 0 {
		text = text[start:]
	}
	if control&windows.SE_DACL_PROTECTED != 0 {
		text = "protected:" + text
	}
	return text
}

// TestWindowsSavePreservesProtectedDACL проверяет сохранение явных прав и owner
// при замене файла, запретив наследование DACL у первоначального назначения.
func TestWindowsSavePreservesProtectedDACL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "protected.txt")
	raw := []byte("original\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	owner := windowsTestOwner(t, path)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := privateSD(user.User.Sid, false)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	want := windowsTestDACL(t, path)
	gate := &windowsSaveGate{}
	expected := windowsExpected(t, gate, path, raw)
	b, _ := windowsTestSave(t, path, 173, gate)
	options := SaveOptions{Existing: true, Expected: expected}
	prepareWindowsSave(t, b, options, []byte("new\n"))
	if status, err := b.Publish(ctx, options); err != nil || status != SavePublished {
		t.Fatal(status, err)
	}
	if err := b.VerifyPublished(ctx); err != nil {
		t.Fatal(err)
	}
	if got := windowsTestDACL(t, path); got != want || !windowsTestOwner(t, path).Equals(owner) {
		t.Fatal("owner или protected DACL изменены", got, want)
	}
}

// windowsOwnerGate моделирует отказ переноса владельца до либо после публикации.
// Остальные вызовы и учёт дескрипторов сохраняют поведение windowsSaveGate.
type windowsOwnerGate struct {
	windowsSaveGate
	backend         *WindowsSaveBackend
	postPublication bool
	injected        bool
}

// Do возвращает контролируемый отказ при первом security call выбранной фазы.
func (g *windowsOwnerGate) Do(ctx context.Context, call IOCall, action func() error) error {
	b := g.backend
	if b != nil && !g.injected && call.Kind == PermissionsCall {
		backup := b.evidence.BackupIdentity.System != "" && len(b.owned) != 0 && call.Handle == b.owned[len(b.owned)-1].token
		if (g.postPublication && b.published) || (!g.postPublication && backup) {
			g.injected = true
			return windows.ERROR_PRIVILEGE_NOT_HELD
		}
	}
	return g.windowsSaveGate.Do(ctx, call, action)
}

// TestWindowsSaveOwnerFailuresKeepPublicationOutcome проверяет исходы отказа
// назначения owner: до публикации исходник цел, после публикации ошибка не
// превращается в SaveNotPublished и повторное сохранение не выполняется.
func TestWindowsSaveOwnerFailuresKeepPublicationOutcome(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := "before-publication"
		if after {
			name = "after-publication"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "original.txt")
			old, text := []byte("old\r\n"), []byte("new\r\n")
			if err := os.WriteFile(path, old, 0600); err != nil {
				t.Fatal(err)
			}
			user, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				t.Fatal(err)
			}
			owner := windowsTestOwner(t, path)
			if owner.Equals(user.User.Sid) {
				t.Skip("проверка группового owner требует runner с отличным default owner")
			}
			gate := &windowsOwnerGate{postPublication: after}
			expected := windowsExpected(t, &gate.windowsSaveGate, path, old)
			b, err := OpenWindowsSave(ctx, gate, path, 171, &windowsSaveRecorder{})
			if b != nil {
				t.Cleanup(func() {
					if err := b.Close(context.Background()); err != nil {
						t.Error(err)
					}
					if len(gate.live) != 0 {
						t.Error("утечка handles", len(gate.live))
					}
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			gate.backend = b
			options := SaveOptions{Existing: true, Expected: expected}
			temp, err := b.CreateTemp(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = temp.WriteAt(ctx, text, 0); err != nil {
				t.Fatal(err)
			}
			if err = temp.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if err = temp.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err = b.RecordStage(ctx, SavePrepared); err != nil {
				t.Fatal(err)
			}
			if err = b.CheckDestination(ctx, options); err != nil {
				t.Fatal(err)
			}
			if err = b.RecordStage(ctx, SaveVersionChecked); err != nil {
				t.Fatal(err)
			}
			err = b.ArmPublication(ctx, options)
			if !after {
				if !errors.Is(err, ErrSaveAsRequired) || !gate.injected || gate.publications != 0 {
					t.Fatal("неверный исход preflight", err, gate.injected, gate.publications)
				}
				got, readErr := os.ReadFile(path)
				if readErr != nil || !bytes.Equal(got, old) || !windowsTestOwner(t, path).Equals(owner) {
					t.Fatal("исходник изменён до публикации", readErr)
				}
				backup, statErr := os.Stat(filepath.Join(filepath.Dir(path), b.evidence.Backup))
				if statErr != nil || backup.Size() != 0 {
					t.Fatal("до preflight в backup записаны данные", statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := b.Publish(ctx, options)
			if outcome != SavePublished || !errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || gate.publications != 1 || !gate.injected {
				t.Fatal("неверный исход после ReplaceFileW", outcome, err, gate.publications, gate.injected)
			}
			backup, err := os.ReadFile(filepath.Join(filepath.Dir(path), b.evidence.Backup))
			if err != nil || !bytes.Equal(backup, old) {
				t.Fatal("резервная копия повреждена", err)
			}
			if _, err := b.Publish(ctx, options); err == nil || gate.publications != 1 {
				t.Fatal("повторная публикация после ошибки owner", err)
			}
		})
	}
}

// TestWindowsSaveOwnerChangeIsConflict проверяет, что смена только owner после
// CheckDestination обнаруживается до публикации при неизменных байтах файла.
func TestWindowsSaveOwnerChangeIsConflict(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "original.txt")
	raw := []byte("same bytes\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	owner := windowsTestOwner(t, path)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if owner.Equals(user.User.Sid) {
		t.Skip("проверка смены группового owner требует отличного default owner")
	}
	gate := &windowsSaveGate{}
	expected := windowsExpected(t, gate, path, raw)
	b, _ := windowsTestSave(t, path, 172, gate)
	options := SaveOptions{Existing: true, Expected: expected}
	temp, err := b.CreateTemp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = temp.WriteAt(ctx, []byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	if err = temp.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = temp.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SavePrepared); err != nil {
		t.Fatal(err)
	}
	if err = b.CheckDestination(ctx, options); err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, user.User.Sid, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err = b.RecordStage(ctx, SaveVersionChecked); err != nil {
		t.Fatal(err)
	}
	if err = b.ArmPublication(ctx, options); !errors.Is(err, ErrSaveConflict) || gate.publications != 0 {
		t.Fatal("смена owner не остановила публикацию", err, gate.publications)
	}
}
