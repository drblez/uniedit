//go:build !windows

package update

import (
	"errors"
	"os"
)

// createInstallerDir предоставляет приватный каталог для тестирования загрузки.
func createInstallerDir() (string, error) { return os.MkdirTemp("", "uniedit-update-") }

// Start отклоняет запуск Windows-установщика на других ОС.
func (i *Installer) Start() error {
	return errors.New("установщик предназначен для Windows")
}

// NotifyLaunchFailure применяется только к Windows-выпускам.
func NotifyLaunchFailure() {}
