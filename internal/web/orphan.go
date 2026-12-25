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
	"os/exec"
	"strings"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/store"
)

// linkStatesFn - подмена в тестах: живые линки берутся с роутера,
// не с машины теста
var linkStatesFn = linkStates

// linkStates - состояние линков (true = UP); nil = неизвестно (хост
// без ip(8), например dev-машина) - тогда детект отключён
func linkStates() map[string]bool {
	data, err := exec.Command("ip", "-o", "link", "show").CombinedOutput()
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for _, ln := range strings.Split(string(data), "\n") {
		f := strings.Fields(ln)
		if len(f) < 3 {
			continue
		}
		dev := strings.TrimSuffix(f[1], ":")
		if i := strings.IndexByte(dev, '@'); i >= 0 {
			dev = dev[:i]
		}
		out[dev] = strings.Contains(ln, "state UP")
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

// ifaceBroken - устройство не принадлежит живому пулу и линк не UP
// (отсутствует, DOWN или снесён на роутере): трафик через него не идёт
func (s *Server) ifaceBroken(device string, links, pools map[string]bool) bool {
	if device == "" || pools[device] {
		return false
	}
	up, ok := links[device]
	return !ok || !up
}

// brokenIfaces - битые интерфейсы среди задействованных группами
// (основной + запасной по политике)
func (s *Server) brokenIfaces(groups []magitrickle.Group, policies map[string]store.GroupPolicy) map[string]bool {
	links := linkStatesFn()
	if links == nil {
		return nil
	}
	pools := s.poolDevices()
	broken := map[string]bool{}
	for _, g := range groups {
		check := func(d string) {
			if s.ifaceBroken(d, links, pools) {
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
	if broken == nil {
		return
	}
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
			found, err := s.toggleGroupInternal(ctx, g.ID, false)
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
