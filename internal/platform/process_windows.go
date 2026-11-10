//go:build windows

package platform

import (
	"golang.org/x/sys/windows"
	"os/exec"
	"syscall"
)

// ConfigureWorkerCommand задаёт command отдельную процессную группу
// worker (на Windows также скрывает консоль). Не запускает процесс; вызывающий
// обязан затем Start/Wait, физическое владение не передаётся.
func ConfigureWorkerCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}

// InitializeWorkerRole принимает закрытую role State/Viewport/Bulk.
// Для Bulk снижает приоритет только собственной группы/процесса; возвращает
// ошибку ОС либо ErrInvalid для неизвестной роли/небезопасной группы.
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
