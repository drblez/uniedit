//go:build linux || darwin

package platform

import (
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"syscall"
)

func ConfigureWorkerCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
func InitializeWorkerRole(role string) error {
	switch role {
	case "State", "Viewport":
		return nil
	case "Bulk":
		// Нельзя менять nice всей терминальной группы при ручном запуске.
		if unix.Getpgrp() != os.Getpid() {
			return ErrInvalid
		}
		return unix.Setpriority(unix.PRIO_PGRP, os.Getpid(), 10)
	default:
		return ErrInvalid
	}
}
