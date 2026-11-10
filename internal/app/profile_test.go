package app

import (
	"git.drblez.ru/drblez/uniedit/internal/session"
	"testing"
)

// TestProfileConflictsRejectBeforeApply проверяет неизменность рабочей настройки.
func TestProfileConflictsRejectBeforeApply(t *testing.T) {
	current := session.DefaultProfile("Classic")
	for _, key := range []string{"Alt+F4", "Ctrl+Alt+Delete", "Meta+Q", "Ctrl+S", "A"} {
		next := session.DefaultProfile("ISPF Enhanced")
		next.Shortcuts[5] = key
		if err := ValidateProfile(next); err == nil {
			t.Fatal("conflict accepted", key)
		}
		if current.Name != "Classic" || current.Panels.Commands {
			t.Fatal("changed configuration")
		}
	}
	good := session.DefaultProfile("ISPF Enhanced")
	good.Shortcuts[5] = "Ctrl+Shift+F2"
	if err := ValidateProfile(good); err != nil {
		t.Fatal(err)
	}
}
