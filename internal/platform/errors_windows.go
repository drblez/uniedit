//go:build windows

package platform

import (
	"errors"
	"golang.org/x/sys/windows"
)

// noSpaceError распознаёт платформенную ошибку нехватки диска без сравнения/показа её текста.
func noSpaceError(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL) || errors.Is(err, windows.ERROR_DISK_QUOTA_EXCEEDED)
}
