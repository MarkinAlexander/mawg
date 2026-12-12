package relay

import (
	"fmt"
	"net/netip"
	"strings"
)

// InterceptSpec - правило перехвата: TCP-пакеты с назначением в Source
// редиректятся на локальный порт Port. Решение о пуле принимает
// резолвер по оригинальному адресу - netfilter здесь только наведение;
// ограничение по источнику (локальные сегменты) добавляют реализации
// перехвата - WAN-хосты в relay попадать не должны.
type InterceptSpec struct {
	Source netip.Prefix
	Port   int
}

// Interceptor - netfilter-перехват IP Override (платформенная часть):
// Keenetic - iptables REDIRECT, OpenWrt - nftables redirect. Реализации
// идемпотентны: Apply приводит правила к desired-множеству (лишние
// снимают, недостающие ставят), Remove убирает всё своё.
type Interceptor interface {
	Apply(desired []InterceptSpec) error
	Remove() error
}

// CompileIntercept - desired-множество перехвата: источники всех активных
// пулов (объединение, дубликаты схлопываются, порядок сохраняется).
func CompileIntercept(pools []PoolRules, port int) ([]InterceptSpec, error) {
	seen := map[netip.Prefix]bool{}
	var out []InterceptSpec
	for _, p := range pools {
		if !p.Enabled {
			continue
		}
		for _, src := range p.Sources {
			pfx, err := ParseSource(src)
			if err != nil {
				return nil, fmt.Errorf("пул %s: %w", p.PoolID, err)
			}
			if seen[pfx] {
				continue
			}
			seen[pfx] = true
			out = append(out, InterceptSpec{Source: pfx, Port: port})
		}
	}
	return out, nil
}

// PoolRules - правила подмены одного пула для компиляции перехвата.
type PoolRules struct {
	PoolID  string
	Enabled bool
	Sources []string
}

// ruleArgs - аргументы iptables-правила перехвата (каноническая форма,
// по ней же diff в KeeneticInterceptor): источник = локальный сегмент,
// назначение = исходный адрес правила, только TCP.
func ruleArgs(seg string, spec InterceptSpec) []string {
	return []string{
		"-s", canonicalCIDR(seg),
		"-d", canonicalAddr(spec.Source),
		"-p", "tcp",
		"-j", "REDIRECT",
		"--to-ports", fmt.Sprint(spec.Port),
	}
}

// canonicalAddr - каноническая форма адреса назначения для сверки с
// выводом netfilter: и `nft list`, и `iptables -S` не показывают полную
// маску (/32, /128) - адрес выводится без неё. Без этой нормализации
// diff никогда не совпадает, и housekeeping пересобирает правила каждый
// тик (на OpenWrt - с удвоением: nft -f дописывает правила, а не
// заменяет цепочку; проверено live на OpenWrt 25.12).
func canonicalAddr(pfx netip.Prefix) string {
	if pfx.Bits() == pfx.Addr().BitLen() {
		return pfx.Addr().String()
	}
	return pfx.String()
}

// canonicalCIDR - то же для строкового CIDR источника (LocalSubnet):
// /32 у сегмента встречается редко, но нормализация дешёвая.
func canonicalCIDR(s string) string {
	return strings.TrimSuffix(s, "/32")
}

func joinArgs(args []string) string { return strings.Join(args, " ") }