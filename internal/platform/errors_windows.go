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

// notFoundError распознаёт отсутствие файла или пути в NTSTATUS от NtCreateFile:
// windows.NTStatus не реализует Is, и errors.Is(err, os.ErrNotExist) для него ложно.
func notFoundError(err error) bool { return ntNotFound(err) }
