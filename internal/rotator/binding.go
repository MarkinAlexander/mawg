package rotator

import (
	"net/netip"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/store"
)

// bindingAutopilot - автопилот привязки (слово владельца 19.12.2026:
// порядок набора важнее v6, mawg не держит группу за v6-интерфейс).
// Привязка с v6-целями: текущий интерфейс доказанно без рабочего v6 -
// привязка приостанавливается (перехват снят, трафик к целям идёт
// обычным маршрутом туннеля); v6 вернулся - привязка возобновляется
// сама. Пользовательские выключения (MT enabled=false без нашего флага)
// автопилотом не трогаются. noData - решений нет.
func (e *Engine) bindingAutopilot(groups []magitrickle.Group) {
	suspended := e.store.BindingSuspended()
	for i := range groups {
		g := &groups[i]
		ov := g.IpOverride
		if ov == nil {
			continue
		}
		if !e.store.GroupPolicy(g.ID).Default() && !e.bundleGroupIDs()[g.ID] {
			// группа под политикой вне набора (onDead=iface): v6-смерть
			// целей ведёт v6Failover - увод на запасной с рабочим v6
			// (17.12); подвесить привязку здесь значило бы спрятать сигнал
			// от политики. Наборные группы - наоборот: движение владеет
			// набор (порядок - закон), а привязкой управляет автопилот
			continue
		}
		was := suspended[g.ID]
		if !ov.Enabled {
			// выключена в MT: под нашим флагом - автоприостановка; v6
			// вернулся на интерфейсе (проба интерфейса, независимо от
			// привязки) - возобновляем. Без флага - выключено
			// пользователем, не трогаем
			if was && e.bindingResumeReady(g.Interface) {
				if err := e.setBindingEnabled(g, true); err == nil {
					e.store.MutateBindingSuspended(g.ID, false)
					e.store.LogEvent("policy", "binding", "группа "+g.Name+" ("+g.ID+"): появился IPv6 на "+g.Interface+", привязка возобновлена")
				}
			}
			continue
		}
		if len(ipv6OverrideTargets(*g)) == 0 {
			continue
		}
		switch e.v6FitOf(g.Interface, *g) {
		case v6Broken:
			if err := e.setBindingEnabled(g, false); err == nil {
				e.store.MutateBindingSuspended(g.ID, true)
				e.store.LogEvent("policy", "binding", "группа "+g.Name+" ("+g.ID+"): интерфейс "+g.Interface+" без рабочего IPv6, привязка приостановлена - вернётся автоматически")
			}
		case v6Ready:
			if was {
				if err := e.setBindingEnabled(g, true); err == nil {
					e.store.MutateBindingSuspended(g.ID, false)
					e.store.LogEvent("policy", "binding", "группа "+g.Name+" ("+g.ID+"): IPv6 на "+g.Interface+" вернулся, привязка возобновлена")
				}
			}
		}
	}
}

// setBindingEnabled - переключатель исполняемого состояния привязки в MT
// (правила не трогаются, только Enabled).
func (e *Engine) setBindingEnabled(g *magitrickle.Group, enabled bool) error {
	return e.applyGroupChanges("binding:"+g.ID, func(groups []magitrickle.Group) bool {
		for i := range groups {
			if groups[i].ID != g.ID || groups[i].IpOverride == nil {
				continue
			}
			ov := *groups[i].IpOverride
			if ov.Enabled == enabled {
				return false
			}
			ov.Enabled = enabled
			groups[i].IpOverride = &ov
			return true
		}
		return false
	})
}

// bindingResumeReady - текущий интерфейс снова имеет рабочий IPv6.
// Критерий - проба интерфейса по его цели (autoProbeV6 для туннелей без
// явной), НЕ привязка: с приостановленной привязкой у группы нет
// v6-целей в статусе, и цель-критерий зациклил бы автопилот
// (suspend -> цели исчезли -> «здоров» -> resume -> ...).
func (e *Engine) bindingResumeReady(device string) bool {
	return e.ipv6ProbeStatus(device, e.ipv6ProbeForDevice(device)) == IPv6StatusOK
}

// clearStaleDegraded - флаг degraded с исчезнувшим исходным интерфейсом
// (пул удалён, туннель чужого софта пропал) навсегда блокирует политику
// группы: restore-ветка ждёт оживления исходника, failover-ветка
// недостижима (прод-кейс 18.12.2026: telegram с флагом на давно мёртвый
// awgfree не переключался на запасной вовсе, пока флаг не сняли руками).
// Исчезновение N циклов подряд - флаг мусор: сброс с событием; живая

// периодическая пере-резолюция доменов каскадов.
func ipv6OverrideTargets(group magitrickle.Group) []string {
	if group.IpOverride == nil || !group.IpOverride.Enabled {
		return nil
	}
	var targets []string
	for _, rule := range group.IpOverride.Rules {
		if rule.On != nil && !*rule.On {
			continue
		}
		if addr, err := netip.ParseAddr(rule.Target); err == nil && addr.Is6() {
			targets = append(targets, rule.Target)
		}
	}
	return targets
}

func (e *Engine) ipv6GroupStatus(device string, group magitrickle.Group) string {
	targets := ipv6OverrideTargets(group)
	if len(targets) == 0 {
		return IPv6StatusOK
	}
	routes, ok := e.ipv6RouteSnapshot()
	if !ok {
		return IPv6StatusUnknown
	}
	if !platform.HasIPv6Route(routes, device) {
		return IPv6StatusNotConfigured
	}
	for _, target := range targets {
		if !platform.HasIPv6RouteTo(routes, device, target) {
			return IPv6StatusNoRoute
		}
	}
	probe := e.ipv6ProbeForDevice(device)
	return e.ipv6ProbeStatus(device, probe)
}

func (e *Engine) ipv6ProbeForDevice(device string) *store.ProbeConfig {
	for _, pool := range e.store.Pools() {
		if pool.DeviceName() == device {
			return pool.Settings.ProbeV6
		}
	}
	return e.store.IfaceProbeV6(device)
}

func (e *Engine) groupInterfaceHealth(group magitrickle.Group, device string, health map[string]bool) (bool, bool) {
	base, known := health[device]
	if !known || !base || len(ipv6OverrideTargets(group)) == 0 {
		return base, known
	}
	switch e.ipv6GroupStatus(device, group) {
	case IPv6StatusOK:
		return true, true
	case IPv6StatusNotConfigured, IPv6StatusNoRoute, IPv6StatusUnreachable:
		return false, true
	default:
		return false, false
	}
}

func (e *Engine) IPv6GroupStatus(group magitrickle.Group) string {
	if len(ipv6OverrideTargets(group)) == 0 {
		return e.ipv6ProbeStatus(group.Interface, e.ipv6ProbeForDevice(group.Interface))
	}
	return e.ipv6GroupStatus(group.Interface, group)
}
