//go:build linux || darwin

package platform

import (
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"syscall"
)

// ConfigureWorkerCommand задаёт command отдельную процессную группу
// worker (на Windows также скрывает консоль). Не запускает процесс; вызывающий
// обязан затем Start/Wait, физическое владение не передаётся.
func ConfigureWorkerCommand(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// InitializeWorkerRole принимает закрытую role State/Viewport/Bulk.
// Для Bulk снижает приоритет только собственной группы/процесса; возвращает
// ошибку ОС либо ErrInvalid для неизвестной роли/небезопасной группы.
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
