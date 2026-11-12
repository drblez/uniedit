//go:build integration

package qtprobe

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

var application *qt.Application

// init закрепляет исходный OS-поток до generated testing.MainStart. Lock в
// TestMain был поздним: testing мог уже перенести goroutine с initial thread,
// тогда Windows Qt DLL и QApplication получали разные main thread identity.
func init() { runtime.LockOSThread() }

func TestMain(m *testing.M) {
	profile, err := os.MkdirTemp("", "uniedit-qt-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "не удалось создать тестовый профиль")
		os.Exit(1)
	}
	_ = os.Setenv("XDG_CONFIG_HOME", filepath.Join(profile, "config"))
	_ = os.Setenv("XDG_CACHE_HOME", filepath.Join(profile, "cache"))
	_ = os.Setenv("XDG_STATE_HOME", filepath.Join(profile, "state"))
	if os.Getenv("UNIEDIT_QT_NATIVE") != "1" {
		_ = os.Setenv("QT_QPA_PLATFORM", "offscreen")
		_ = os.Setenv("QT_QPA_PLATFORMTHEME", "generic")
	}
	// Нативная проба сохраняет тему платформы: generic скрывала GTK3-конфликт
	// FindNext/Ctrl+G, который завершал настоящую инициализацию приложения.
	_ = os.Setenv("QT_STYLE_OVERRIDE", "Fusion")
	_ = os.Setenv("QT_IM_MODULE", "compose")
	if runtime.GOOS == "windows" && os.Getenv("UNIEDIT_QT_NATIVE") == "1" {
		// Нативный Windows тест использует настройки поставочного exe: generic
		// platform theme и принудительный Fusion относятся только к headless.
		_ = os.Unsetenv("QT_IM_MODULE")
		_ = os.Unsetenv("QT_STYLE_OVERRIDE")
		_ = os.Unsetenv("QT_QPA_PLATFORMTHEME")
	}
	// Явный профиль диагностики сравнивает Windows 11 и Fusion; обычный
	// native gate по-прежнему сохраняет производственный выбор темы.
	if style := os.Getenv("UNIEDIT_TEST_QT_STYLE"); style != "" {
		_ = os.Setenv("QT_STYLE_OVERRIDE", style)
	}
	typingDiagnostics()
	application, err = qt.NewApplication()
	if err != nil {
		fmt.Fprintln(os.Stderr, "не удалось создать тестовый QApplication")
		os.Exit(1)
	}
	if err = application.Show(); err != nil {
		fmt.Fprintln(os.Stderr, "не удалось создать тестовую оболочку")
		os.Exit(1)
	}
	result := make(chan int, 1)
	go func() { code := m.Run(); result <- code; _ = application.Quit() }()
	_, err = application.Run()
	code := <-result
	if err != nil {
		code = 1
	}
	if err = application.Dispose(); err != nil {
		code = 1
	}
	if err = os.RemoveAll(profile); err != nil {
		code = 1
	}
	os.Exit(code)
}
