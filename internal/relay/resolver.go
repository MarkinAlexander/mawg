// Package relay - Native Relay MAWG: лёгкое прозрачное проксирование
// TCP-соединений через существующие нативные WG/AWG-интерфейсы с
// подменой адреса назначения (IP Override, этап 1).
//
// Архитектура (док docs/native-relay.md): Netfilter перехватывает
// соединение и ведёт его на локальный порт relay; DestinationResolver
// определяет конечный адрес из оригинального; исходящее соединение
// привязывается к системному интерфейсу пула (SO_BINDTODEVICE). Через
// userspace проходит только трафик с активными правилами подмены -
// остальная маршрутизация остаётся нативной.
//
// Этапы 2-4 (UDP relay, FakeIP, выборочный FakeIP) - архитектурный
// ориентир, не реализован: DestinationResolver - точка расширения
// (FakeIPResolver подменит StaticResolver без изменения relay).
package relay

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync/atomic"

	"mawg/internal/store"
)

// DefaultPort - локальный TCP-порт listener'а, если Settings.RelayPort
// не задан. Порт слушается на 0.0.0.0 (Keenetic REDIRECT доставляет
// соединение на адрес приёмлемого интерфейса, не на 127.0.0.1 -
// проверено live); защита от WAN - резолвер: оригинальный адрес вне
// таблица подмены отклоняется, соединение никуда не устанавливается.
const DefaultPort = 9050

// Target - определённое назначение соединения: адрес с портом и пул,
// системный интерфейс которого его несёт.
type Target struct {
	Address netip.AddrPort
	PoolID  string
}

// ErrNoRule - оригинальный адрес не покрыт ни одним активным правилом:
// соединение отклоняется (неявного выхода в WAN нет).
var ErrNoRule = errors.New("нет правила IP Override для адреса")

// DestinationResolver - определение конечного адреса назначения.
// Этап 1 реализует StaticResolver (таблица IP Override); этап 3
// (FakeIPResolver) подключится к тому же интерфейсу, не меняя relay.
// Resolve вызывается один раз на соединение - правки таблицы не
// затрагивают уже установленные соединения.
type DestinationResolver interface {
	Resolve(original netip.AddrPort) (Target, error)
}

// compiledRule - правило подмены в готовом к поиску виде.
type compiledRule struct {
	sources []netip.Prefix
	target  netip.Addr
	poolID  string
}

// StaticResolver - таблица правил IP Override: первое подходящее
// активное правило побеждает (порядок из store значим, не сортируется).
// Правила хранятся атомарным снимком: гонки между Sync и соединениями
// нет, обновление таблицы не блокирует резолв.
type StaticResolver struct {
	rules atomic.Pointer[[]compiledRule]
}

// NewStaticResolver - резолвер с готовой таблицей (Sync подменяет
// снимок через SetRules).
func NewStaticResolver(rules []compiledRule) *StaticResolver {
	r := &StaticResolver{}
	r.SetRules(rules)
	return r
}

// SetRules - атомарная подмена таблицы правил.
func (r *StaticResolver) SetRules(rules []compiledRule) {
	r.rules.Store(&rules)
}

// Resolve - назначение для оригинального адреса: адрес правила +
// оригинальный порт (порт оригинала сохраняется всегда).
func (r *StaticResolver) Resolve(original netip.AddrPort) (Target, error) {
	for _, rule := range *r.rules.Load() {
		for _, src := range rule.sources {
			if src.Contains(original.Addr()) {
				return Target{Address: netip.AddrPortFrom(rule.target, original.Port()), PoolID: rule.poolID}, nil
			}
		}
	}
	return Target{}, ErrNoRule
}

// CompileRules - правила store в рабочий вид: источники - IPv4/CIDR
// (перехват исходных IPv6-соединений вне рамок первой версии), цель -
// IPv4 или IPv6. Выключенные правила (RuleOn()==false) пропускаются.
// Порядок сохраняется. Ошибки - с указанием индекса правила.
func CompileRules(poolID string, rules []store.OverrideRule) ([]compiledRule, error) {
	out := make([]compiledRule, 0, len(rules))
	for i, rule := range rules {
		if !rule.RuleOn() {
			continue
		}
		if len(rule.Sources) == 0 {
			return nil, fmt.Errorf("правило %d: нет исходных адресов", i+1)
		}
		srcs := make([]netip.Prefix, 0, len(rule.Sources))
		for _, s := range rule.Sources {
			p, err := ParseSource(s)
			if err != nil {
				return nil, fmt.Errorf("правило %d: %w", i+1, err)
			}
			srcs = append(srcs, p)
		}
		target, err := ParseTarget(rule.Target)
		if err != nil {
			return nil, fmt.Errorf("правило %d: %w", i+1, err)
		}
		out = append(out, compiledRule{sources: srcs, target: target, poolID: poolID})
	}
	return out, nil
}

// ParseSource - исходный адрес правила: IPv4 или IPv4/CIDR (каноническая
// форма; IPv6-источники в первой версии не перехватываются).
func ParseSource(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Prefix{}, errors.New("пустой исходный адрес")
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		if p.Addr().Is4() {
			return p, nil
		}
		return netip.Prefix{}, fmt.Errorf("%s: IPv6-источники пока не поддерживаются", s)
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%s: не IP и не подсеть", s)
	}
	if !addr.Is4() {
		return netip.Prefix{}, fmt.Errorf("%s: IPv6-источники пока не поддерживаются", s)
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// ParseTarget - адрес назначения: IPv4 или IPv6 (без порта - порт
// сохраняется из оригинального соединения).
func ParseTarget(s string) (netip.Addr, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, errors.New("пустой адрес назначения")
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%s: не IP-адрес", s)
	}
	return addr, nil
}