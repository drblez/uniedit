//go:build windows

package platform

import (
	"golang.org/x/sys/windows"
	"os/exec"
	"syscall"
)

func ConfigureWorkerCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}
func InitializeWorkerRole(role string) error {
	switch role {
	case "State", "Viewport":
		return nil
	case "Bulk":
		return windows.SetPriorityClass(windows.CurrentProcess(), windows.BELOW_NORMAL_PRIORITY_CLASS)
	default:
		return ErrInvalid
	}
}
