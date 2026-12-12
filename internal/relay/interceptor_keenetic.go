package relay

import (
	"errors"
	"fmt"
	"strings"

	"mawg/internal/platform"
)

// overrideChain - собственная цепочка nat-таблицы (чужие цепочки не
// трогаем, кроме одного jump'а в PREROUTING).
const overrideChain = "MAWG_OVERRIDE"

// KeeneticInterceptor - iptables REDIRECT (Keenetic/NetCraze).
// Jump ставится в НАЧАЛО nat PREROUTING (-I PREROUTING 1): проверено
// live на KeeneticOS 5.2 Beta 1 - правило в конце цепочки не матчится,
// сервисные цепочки NDM (_NDM_DNAT, MT_*) завершают обработку раньше.
// REDIRECT подменяет назначение на адрес приёмлемого интерфейса (не
// 127.0.0.1), поэтому relay слушает 0.0.0.0, а от WAN защищён
// ограничением источника (локальные сегменты) и резолвером.
type KeeneticInterceptor struct {
	// run - вызов iptables (stderr включён в вывод; инъекция для тестов).
	run func(args ...string) (string, error)
	// subnets - локальные IPv4-подсети роутера (источники перехвата).
	subnets func() ([]platform.LocalSubnet, error)
}

func NewKeeneticInterceptor(run func(args ...string) (string, error), subnets func() ([]platform.LocalSubnet, error)) *KeeneticInterceptor {
	return &KeeneticInterceptor{run: run, subnets: subnets}
}

// Apply - привести правила к desired. Пустое множество - полный снос.
func (k *KeeneticInterceptor) Apply(desired []InterceptSpec) error {
	if len(desired) == 0 {
		return k.Remove()
	}
	segs, err := k.subnets()
	if err != nil {
		return fmt.Errorf("локальные подсети: %w", err)
	}
	if len(segs) == 0 {
		return errors.New("на роутере нет описанных LAN-сегментов - перехват без ограничения источника не ставится (WAN-трафик не должен попадать в relay)")
	}
	if _, err := k.run("-t", "nat", "-N", overrideChain); err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("цепочка %s: %w", overrideChain, err)
	}
	// jump: есть - не трогаем, нет - ставим в начало (идемпотентно)
	if _, err := k.run("-t", "nat", "-C", "PREROUTING", "-j", overrideChain); err != nil {
		if _, err := k.run("-t", "nat", "-I", "PREROUTING", "1", "-j", overrideChain); err != nil {
			return fmt.Errorf("jump PREROUTING -> %s: %w", overrideChain, err)
		}
	}
	cur, err := k.currentRules()
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, seg := range segs {
		for _, spec := range desired {
			want[joinArgs(ruleArgs(seg.CIDR, spec))] = true
		}
	}
	for _, rule := range cur {
		if !want[rule] {
			if _, err := k.run(append([]string{"-t", "nat", "-D", overrideChain}, strings.Split(rule, " ")...)...); err != nil {
				return fmt.Errorf("снятие правила %q: %w", rule, err)
			}
		}
	}
	for rule := range want {
		if !containsStr(cur, rule) {
			if _, err := k.run(append([]string{"-t", "nat", "-A", overrideChain}, strings.Split(rule, " ")...)...); err != nil {
				return fmt.Errorf("правило %q: %w", rule, err)
			}
		}
	}
	return nil
}

// Remove - снос всех своих правил (идемпотентно, ошибки игнорируются:
// функция выключена - снятие уже снятого не ошибка).
func (k *KeeneticInterceptor) Remove() error {
	_, _ = k.run("-t", "nat", "-D", "PREROUTING", "-j", overrideChain)
	if out, err := k.run("-t", "nat", "-S", overrideChain); err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "-A "+overrideChain+" ") {
				continue
			}
			_, _ = k.run(append([]string{"-t", "nat", "-D", overrideChain}, strings.Split(strings.TrimPrefix(line, "-A "+overrideChain+" "), " ")...)...)
		}
	}
	_, _ = k.run("-t", "nat", "-F", overrideChain)
	_, _ = k.run("-t", "nat", "-X", overrideChain)
	return nil
}

// currentRules - текущие правила цепочки из вывода `iptables -S`.
func (k *KeeneticInterceptor) currentRules() ([]string, error) {
	out, err := k.run("-t", "nat", "-S", overrideChain)
	if err != nil {
		return nil, fmt.Errorf("чтение цепочки %s: %w", overrideChain, err)
	}
	var rules []string
	prefix := "-A " + overrideChain + " "
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			rules = append(rules, strings.TrimPrefix(line, prefix))
		}
	}
	return rules, nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}