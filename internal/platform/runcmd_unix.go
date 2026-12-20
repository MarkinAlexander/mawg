//go:build unix

package platform

import (
	"os/exec"
	"syscall"
)

// setupTreeKill - своя группа процессов: по таймауту убивается вся
// группа, иначе у sh -c 'a | b' выживают осиротевшие участники пайплайна.
func setupTreeKill(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree - вся группа (пайплайны shell-скриптов) и сам процесс. Зовётся
// os/exec после того, как процесс уже запущен (WaitCancelDelay держит
// ожидание до старта), поэтому Process здесь не пустой.
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	// ESRCH - группа уже ушла
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
	return nil
}
