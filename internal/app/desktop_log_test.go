package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp/syntax"
	"strings"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestDesktopLogSourceFailureKeepsWorkerCode проверяет причину отказа
// инспектора и отсутствие пути или произвольного текста в журнале.
func TestDesktopLogSourceFailureKeepsWorkerCode(t *testing.T) {
	for _, code := range []string{"AccessDenied", "UnsafeSource", "NotFound", "IOFailure", "секретный текст"} {
		t.Run(code, func(t *testing.T) {
			inspector := openInspector(func(context.Context, string) (source.Metadata, error) {
				return source.Metadata{}, &worker.RemoteError{Code: code, OperationID: 17, RequestID: 23}
			})
			path := filepath.Join(t.TempDir(), "секретный файл.txt")
			_, err := source.OpenFileSource(t.Context(), inspector, 1, path, source.OpenOptions{Generation: 1})
			if err == nil {
				t.Fatal("отказ инспектора не передан")
			}
			if code == "секретный текст" {
				code = "InternalFailure"
			}
			text := desktopLogError(err)
			if !strings.Contains(text, "worker "+code+" (operation=17 request=23)") || strings.Contains(text, "секретный") {
				t.Fatal(text)
			}
		})
	}
}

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
