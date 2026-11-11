package app

import (
	"errors"
	"fmt"
	"regexp/syntax"
	"strings"
	"testing"
)

// TestDesktopLogErrorMasksPathsAndSearchPattern проверяет FR-058: в журнал не
// попадают пути и образец поиска из текста ошибки.
func TestDesktopLogErrorMasksPathsAndSearchPattern(t *testing.T) {
	for _, path := range []string{`C:\Users\user\secret.txt`, `\\server\share\a.log`, `/home/user/secret.txt`} {
		text := desktopLogError(fmt.Errorf("открытие %s: %w", path, ErrInvalid))
		if strings.Contains(text, "secret") || strings.Contains(text, "share") || !strings.Contains(text, "<путь>") {
			t.Fatal(text)
		}
	}
	// Готовая ошибка parser сохраняет секретный образец в Expr; компилировать
	// заведомо неверный строковый литерал ради проверки маскирования не нужно.
	err := &syntax.Error{Code: syntax.ErrMissingParen, Expr: "tajnoe("}
	if text := desktopLogError(errors.Join(ErrInvalid, err)); strings.Contains(text, "tajnoe") || !strings.HasPrefix(text, "регулярное выражение: ") {
		t.Fatal(text)
	}
	if desktopLogError(nil) != "" {
		t.Fatal("nil")
	}
	panicked := Guard(1, Open, func() error {
		var values []int
		_ = values[1]
		return nil
	})
	if text := desktopLogError(panicked); !strings.Contains(text, "index out of range") || !strings.Contains(text, "desktop_log_test.go:") {
		t.Fatal(text)
	}
}
