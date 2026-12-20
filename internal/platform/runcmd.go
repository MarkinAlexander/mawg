package platform

import (
	"context"
	"fmt"
	"os/exec"
	"sync/atomic"
	"time"
)

// RunBoundedOutput / RunBoundedCombined - запуск внешней команды с потолком
// по времени. На роутере с битым интерфейсом или флешкой ip/wg/wc могут
// зависнуть навсегда: без потолка каждый опрос панели и ротатора плодит
// новый повисший процесс, вместе они съедают CPU. При таймауте убивается
// вся группа процессов: у sh -c 'a | b' иначе выживают осиротевшие
// участники пайплайна (opkg|grep, df|tail|awk).

// RunBoundedOutput - stdout-вывод команды (cmd.Output()).
func RunBoundedOutput(cmd *exec.Cmd, timeout time.Duration) (string, error) {
	c, k := withTimeout(cmd, timeout)
	defer k.cancel()
	out, err := c.Output()
	return result(c, k, out, err, timeout)
}

// RunBoundedCombined - stdout+stderr (cmd.CombinedOutput()).
func RunBoundedCombined(cmd *exec.Cmd, timeout time.Duration) (string, error) {
	c, k := withTimeout(cmd, timeout)
	defer k.cancel()
	out, err := c.CombinedOutput()
	return result(c, k, out, err, timeout)
}

// clock - контекст команды и отметка «потолок истёк». Отметку ставит
// Cancel, который os/exec зовёт ровно на истечении потолка, - и читает
// она только после того, как сборщик вывода вернулся, так что гонки нет.
type clock struct {
	cancel  func()
	expired atomic.Bool
}

// withTimeout - команда, привязанная к контексту с потолком времени.
// Убивает сам os/exec через Cancel, уже после запуска процесса и под
// синхронизацией с ним. Раньше убийца жил в другой горутине и читал
// cmd.Process, когда истекал таймаут: на коротком таймауте читался нулевой
// Process, команда не убивалась, вызывающий навсегда ждал вывода (гонка,
// поймана детектором на VM 20.12).
//
// Переносятся Path, Args и Env - всё, что задают вызывающие. Потоки не
// переносятся: Output и CombinedOutput сами подключают пайпы.
func withTimeout(cmd *exec.Cmd, timeout time.Duration) (*exec.Cmd, *clock) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	c := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	c.Args = append([]string(nil), cmd.Args...)
	c.Env = cmd.Env
	setupTreeKill(c)
	k := &clock{cancel: cancel}
	c.Cancel = func() error {
		k.expired.Store(true)
		return killTree(c)
	}
	// после SIGKILL группа уходит сразу, но пайпы могут держаться у
	// потомков, отсоединившихся от группы: не ждать их вечно
	c.WaitDelay = waitDelay
	return c, k
}

// result - потолок истёк, если его отметил Cancel. Тип ошибки тут не
// помощник: убитый SIGKILL процесс выходит с неуспешным кодом, и os/exec
// в этом случае возвращает обычный exit status без ошибки контекста.
func result(c *exec.Cmd, k *clock, out []byte, err error, timeout time.Duration) (string, error) {
	if k.expired.Load() {
		return string(out), fmt.Errorf("таймаут %s: %s убит(ы): %w", timeout, c.Path, err)
	}
	return string(out), err
}

// waitDelay - сколько os/exec ждёт вывода после убийства, прежде чем
// отцепить пайпы.
const waitDelay = 2 * time.Second
