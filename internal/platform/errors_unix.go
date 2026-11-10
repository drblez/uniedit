//go:build linux || darwin

package platform

import (
	"errors"
	"golang.org/x/sys/unix"
)

// noSpaceError распознаёт платформенную ошибку нехватки диска без сравнения/показа её текста.
func noSpaceError(err error) bool { return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) }

// notFoundError: на Unix отсутствие пути распознаёт errors.Is(err, os.ErrNotExist).
func notFoundError(error) bool { return false }
