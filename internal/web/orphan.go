package web

// Группы-сироты и мёртвые запасные интерфейсы: включённая группа MT,
// чей интерфейс исчез (пул удалили в панели или интерфейс снесли на
// роутере), молча льёт трафик в никуда и валит каждый save групп.
// mawg сам выключает таких сирот, сам снимает мёртвые запасные из
// политик и помечает всё в панели. Выключенные сироты остаются
// храниться в MT (исключать их из PUT нельзя - поедут id-привязки
// политик и каскадов), панель помечает их для уборки.

import (
	"context"
	"os"
	"strings"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/store"
)

// linkStatesFn - подмена в тестах: живые линки берутся с роутера,
// не с машины теста
var linkStatesFn = linkStates

// linkStates - устройства ядра и их админ-состояние (true = поднят,
// IFF_UP); nil = нет /sys/class/net (dev-машина) - тогда детект живых
// линков отключён. Раньше тут был `ip -o link` и operstate: у
// виртуальных устройств (wg/tun/ppp) operstate UNKNOWN даже когда
// туннель возит трафик - живые nwg/ppp помечались битыми и свип
// вырубал их группы (прод 29.12: «интерфейс не найден» при идущих
// пробах через туннель)
func linkStates() map[string]bool {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil
	}
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		out[e.Name()] = platform.LinkUpFlag(e.Name())
	}
	return out
}

func (s *Server) poolDevices() map[string]bool {
	out := map[string]bool{}
	for _, p := range s.store.Pools() {
		if d := p.DeviceName(); d != "" {
			out[d] = true
		}
	}
	return out
}

// brokenIfaces - битые интерфейсы среди задействованных группами
// (основной + запасной по политике). Битое: устройства нет в ядре
// (пул удалён, туннель чужой исчез, ppp-сессия упала) либо линк на
// месте, но опущен админом. Карта линков шире слотов/туннелей/пулов:
// групповая привязка бывает и на имя мимо их списка (ppp0 у Direct).
// Нет карты (dev-машина) - битым считается только имя мимо
// knownDevices
func (s *Server) brokenIfaces(groups []magitrickle.Group, policies map[string]store.GroupPolicy) map[string]bool {
	known := s.knownDevices()
	pools := s.poolDevices()
	links := linkStatesFn()
	broken := map[string]bool{}
	for _, g := range groups {
		check := func(d string) {
			if d == "" || pools[d] {
				return // живой пул перевешивает
			}
			if d == "blackhole" {
				return // синтетическое имя, в ядре его не бывает
			}
			if links == nil {
				if !known[d] {
					broken[d] = true
				}
				return
			}
			up, ok := links[d]
			if !ok {
				broken[d] = true
				return
			}
			if !up {
				broken[d] = true
			}
		}
		check(g.Interface)
		if p, ok := policies[g.ID]; ok && p.OnDead == store.PolicyIface {
			check(p.Iface)
		}
	}
	return broken
}

// fallbackIfaceOf - запасной интерфейс группы (политика "если основной
// недоступен - переключить на запасной"); пусто = запасного нет
func fallbackIfaceOf(g magitrickle.Group, policies map[string]store.GroupPolicy) string {
	p, ok := policies[g.ID]
	if !ok || p.OnDead != store.PolicyIface {
		return ""
	}
	return p.Iface
}

// groupIfacesDead - группа не может маршрутизировать: основной бит и
// запасного нет, или запасной тоже бит
func groupIfacesDead(g magitrickle.Group, fbIface string, broken map[string]bool) bool {
	if !broken[g.Interface] {
		return false
	}
	return fbIface == "" || broken[fbIface]
}

// cleanDeadFallback - снять мёртвый запасной из политики группы: чип
// "если канал пропал" вводит в заблуждение, а MT при применении группы
// спотыкается об несуществующее устройство. Прочие поля политики
// сохраняются
func (s *Server) cleanDeadFallback(id string, p store.GroupPolicy, iface string) {
	p.OnDead = ""
	p.Iface = ""
	if err := s.store.SetGroupPolicy(id, &p); err != nil {
		s.store.LogEvent("magitrickle", "orphan", "мёртвый запасной не снялся: "+id+": "+err.Error())
		return
	}
	s.store.LogEvent("magitrickle", "orphan", "мёртвый запасной снят: группа "+id+" (интерфейс "+iface+" удалён)")
}

// orphanSweep - один проход: мёртвые запасные снимаются из политик,
// включённые сироты выключаются штатным тумблером (тот же путь, что
// кнопка панели), события - в журнал. Каскадные и DNS-служебные группы
// не выключаем (ими управляют умный каскад и вкладка DNS)
func (s *Server) orphanSweep() {
	groups, _, err := s.mtSnapshotCached()
	if err != nil {
		return // MT недоступен - не штормим
	}
	policies := s.store.GroupPoliciesAll()
	broken := s.brokenIfaces(groups, policies)
	cascades := map[string]bool{}
	for _, c := range s.store.Cascades() {
		cascades[c.Group] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, g := range groups {
		fb := fallbackIfaceOf(g, policies)
		mainDead := broken[g.Interface]
		fbDead := fb != "" && broken[fb]

		// мёртвый запасной снимаем независимо от состояния основного
		if fbDead {
			s.cleanDeadFallback(g.ID, policies[g.ID], fb)
		}

		if !g.Enable || !mainDead {
			continue
		}
		s.markOrphanLogGuard(g, cascades, func() {
			found, _, err := s.toggleGroupInternal(ctx, g.ID, false)
			if err != nil {
				s.store.LogEvent("magitrickle", "orphan", "сирота не выключилась: "+g.Name+": "+err.Error())
				return
			}
			if found {
				s.store.LogEvent("magitrickle", "orphan",
					"сирота выключена: "+g.Name+" (интерфейс "+g.Interface+" удалён) - включите после восстановления интерфейса")
			}
		})
	}
}

// markOrphanLogGuard - каскадные и DNS-служебные группы сиротами
// авто-выключения не трогаем: только запись в журнал
func (s *Server) markOrphanLogGuard(g magitrickle.Group, cascades map[string]bool, act func()) {
	if cascades[g.ID] {
		s.store.LogEvent("magitrickle", "orphan",
			"сирота (не выключена автоматически): "+g.Name+" - каскадная группа, интерфейс "+g.Interface+" удалён")
		return
	}
	if strings.HasPrefix(g.Name, dnsZoneGroupPrefix) || g.Name == "dns-tunnel" {
		s.store.LogEvent("magitrickle", "orphan",
			"сирота (не выключена автоматически): "+g.Name+" - DNS-служебная группа, интерфейс "+g.Interface+" удалён")
		return
	}
	act()
}

// OrphanSweepLoop - фон-цикл свипа: первый проход через минуту после
// старта (MT и сеть должны подняться), дальше раз в минуту
func (s *Server) OrphanSweepLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	s.orphanSweep()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.orphanSweep()
		}
	}
}
