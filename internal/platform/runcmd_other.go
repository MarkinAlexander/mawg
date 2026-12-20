//go:build !unix

package platform

import (
	"os/exec"
)

// Windows-сборка для локальной отладки: групп процессов нет, убиваем только
// сам процесс.

func setupTreeKill(cmd *exec.Cmd) {}

// killTree - зовётся os/exec через cmd.Cancel после запуска процесса:
// чтение cmd.Process синхронизировано со Start (гонка, поймана детектором
// на VM 20.12).
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
