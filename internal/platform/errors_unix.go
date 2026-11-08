//go:build linux || darwin

package platform

import (
	"errors"
	"golang.org/x/sys/unix"
)

func noSpaceError(err error) bool { return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) }
