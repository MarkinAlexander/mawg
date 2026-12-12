package relay

import (
	"fmt"
	"sort"
	"strings"

	"mawg/internal/platform"
)

// nftTable - собственная таблица nft (чужие не трогаем).
const nftTable = "mawg_override"

// OpenwrtInterceptor - nftables redirect (OpenWrt). Таблица ip
// mawg_override с chain prerouting (hook dstnat, type nat): правила
// «ip saddr <сегмент> ip daddr <цель> meta l4proto tcp redirect to
// :<порт>».
// Применение атомарное (nft -f -), сравнение - по множеству правил:
// если таблица отсутствует (перезапуск firewall) или правила
// разошлись - полный скрипт применяется заново.
type OpenwrtInterceptor struct {
	// exec - вызов nft (args + stdin скрипта; инъекция для тестов).
	exec func(args []string, stdin string) (string, error)
	// subnets - локальные IPv4-подсети роутера (источники перехвата).
	subnets func() ([]platform.LocalSubnet, error)
}

func NewOpenwrtInterceptor(exec func(args []string, stdin string) (string, error), subnets func() ([]platform.LocalSubnet, error)) *OpenwrtInterceptor {
	return &OpenwrtInterceptor{exec: exec, subnets: subnets}
}

// Apply - привести таблицу к desired. Пустое множество - снос таблицы.
func (o *OpenwrtInterceptor) Apply(desired []InterceptSpec) error {
	if len(desired) == 0 {
		return o.Remove()
	}
	segs, err := o.subnets()
	if err != nil {
		return fmt.Errorf("локальные подсети: %w", err)
	}
	if len(segs) == 0 {
		return fmt.Errorf("на роутере нет описанных LAN-сегментов - перехват без ограничения источника не ставится")
	}
	rules := o.wantRules(segs, desired)
	cur, err := o.exec([]string{"list", "table", "ip", nftTable}, "")
	if err == nil && sameRules(normalizeRuleLines(cur), rules) {
		return nil // уже применено - не пересобираем без необходимости
	}
	// nft -f не заменяет существующую цепочку, а дописывает в неё
	// правила (проверено live на OpenWrt 25.12: повторное применение
	// удваивало строки) - сначала снос таблицы, затем создание. Окно
	// между шагами микро-, остаточные правила снимет следующий
	// housekeeping.
	if err := o.Remove(); err != nil {
		return err
	}
	script := nftScript(rules)
	if _, err := o.exec([]string{"-f", "-"}, script); err != nil {
		return fmt.Errorf("nft: %w", err)
	}
	return nil
}

// Remove - снос таблицы (идемпотентно).
func (o *OpenwrtInterceptor) Remove() error {
	out, err := o.exec([]string{"delete", "table", "ip", nftTable}, "")
	if err != nil && !strings.Contains(out, "does not exist") && !strings.Contains(out, "No such file") {
		return fmt.Errorf("nft delete table: %s %w", strings.TrimSpace(out), err)
	}
	return nil
}

// wantRules - канонические строки правил (сегмент × цель × порт).
// meta l4proto tcp - протокол в nft выбирается именно так («tcp redirect»
// - синтаксическая ошибка); проверено live на OpenWrt 25.12.
func (o *OpenwrtInterceptor) wantRules(segs []platform.LocalSubnet, desired []InterceptSpec) []string {
	var rules []string
	for _, seg := range segs {
		for _, spec := range desired {
			rules = append(rules, fmt.Sprintf("ip saddr %s ip daddr %s meta l4proto tcp redirect to :%d", canonicalCIDR(seg.CIDR), canonicalAddr(spec.Source), spec.Port))
		}
	}
	sort.Strings(rules)
	return rules
}

func nftScript(rules []string) string {
	var b strings.Builder
	// type nat, не filter: redirect - nat-выражение, filter-цепочка
	// отклоняет его «Not supported» (проверено live на OpenWrt 25.12).
	b.WriteString("table ip " + nftTable + " {\n	chain prerouting {\n		type nat hook prerouting priority dstnat; policy accept;\n")
	for _, r := range rules {
		b.WriteString("		" + r + "\n")
	}
	b.WriteString("	}\n}\n")
	return b.String()
}

// normalizeRuleLines - строки правил из вывода nft list: только
// правила redirect, схлопнутые пробелы (формат вывода nft может
// чуть отличаться от входного скрипта - сравниваем по сути).
func normalizeRuleLines(out string) []string {
	var rules []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "redirect to :") {
			rules = append(rules, strings.Join(strings.Fields(line), " "))
		}
	}
	sort.Strings(rules)
	return rules
}

func sameRules(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}