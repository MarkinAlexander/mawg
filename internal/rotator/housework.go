package rotator

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/store"
)

// runHousework - 30-с домашка, разнесённая по чередующимся тикам, чтобы
// её залпы не складывались в один всплеск CPU: чётные тики - бандлы
// (monitorMagitrickle внутри) и фоновые пробы внешних интерфейсов,
// нечётные - сверка OUTPUT-хуков каскадов и политики групп. Каждый шаг
// выполняется раз в минуту вместо 30с - осознанный размен по слову
// владельца «пробы по очереди либо с интервалом».
func (e *Engine) runHousework() {
	if houseworkBundles(e.tickN) {
		e.checkBundles(true)
		e.refreshProbedExternals()
		return
	}
	e.syncCascadeHooks()
	e.checkGroupPolicies()
	e.checkSmartCascades()
	e.maybeRecheckGlitchy()
}

// houseworkBundles - чётные 30-с тики отданы бандлам, нечётные хукам и политикам.
func houseworkBundles(tickN int) bool { return tickN%2 == 0 }

// houseworkRefreshDNS - пере-резолюция доменов каскадов раз в 300с и
// только на нечётных (политических) тиках: 5,15,25... - иначе она
// пропадала бы на чётных после разноса домашки.
func houseworkRefreshDNS(tickN int) bool { return tickN%10 == 5 }

// syncCascadeHooks - сверка OUTPUT-хуков каскадов (была в каждом 30-с
// тике): хук - runtime-состояние iptables, его снимают перезагрузка
// (порядок старта mawg/MagiTrickle не гарантирован), рестарт сети или
// сторонний iptables-restore. SyncHooks идемпотентен и молчит при
// недоступном MT - доделает на следующем цикле.
func (e *Engine) syncCascadeHooks() {
	if e.casc != nil {
		e.casc.SyncHooks()
	}
}

// magitrickle падает сам по себе; раз в тик проверяем живость и поднимаем,
// если работал и умер. Заодно подтягиваем в тень правки из его UI, если
// список не усечён.
func (e *Engine) monitorMagitrickle() {
	if e.mt == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !e.mt.Available(ctx) {
		e.mtStateMu.Lock()
		wasAlive := e.mtEverAlive
		e.mtStateMu.Unlock()
		if wasAlive {
			e.store.LogEvent("magitrickle", "monitor", "magitrickle не отвечает")
			e.healMagitrickle("monitor", time.Minute)
		}
		return
	}
	e.mtStateMu.Lock()
	first := !e.mtEverAlive
	e.mtEverAlive = true
	due := e.now().Sub(e.mtSyncAt) >= time.Minute
	if due {
		e.mtSyncAt = e.now()
	}
	e.mtStateMu.Unlock()
	if first {
		return
	}
	if due {
		// Правила в ядре: Кинетик перезагружает файрвол при применении
		// конфига пула и сносит все цепочки MT. MT их восстанавливает сам, но
		// транзакт может падать (прыжок на несуществующую цепочку,
		// iptables-restore v1.4.21) - тогда API и DNS-прокси живы, а весь
		// трафик групп идёт напрямую. Прод 21.12: группы молча шли мимо
		// туннелей, пока владелец не заметил руками
		if reason, bad := e.mtRulesInKernel(ctx); bad {
			e.store.LogEvent("magitrickle", "monitor", reason+" - перезапускаю демона")
			e.healMagitrickle("monitor", time.Minute)
			return
		}
		// LAN-путь DNS: безобидное имя должно резолвиться так, как это делает
		// клиент локалки. DNS-проба ниже спрашивает сам прокси MT (3553) и не
		// видит, если перенаправление 53 -> 3553 отвалилось вместе с правилами
		if reason, bad := e.lanDNSResolves(); bad {
			e.store.LogEvent("magitrickle", "monitor", reason+" - перезапускаю демона")
			e.healMagitrickle("monitor", time.Minute)
			return
		}
		// DNS-проба через MT: клин save-пути MT (прод-Кинетик 18-19.12)
		// убивал DNS-листенеры 3553 при живом API - LAN DNS стоял, а mawg
		// считал MT здоровым (API-пинг проходил) и не рестартил. Теперь
		// мёртвый DNS = нездоровый MT (heal ниже).
		if !e.mtDNSAlive() {
			e.store.LogEvent("magitrickle", "monitor", "DNS-проба через MT не ответила - DNS-листенеры мертвы при живом API, перезапускаю демона")
			e.healMagitrickle("monitor", time.Minute)
			return
		}
		// усечение рантайма MT при живом API (сорванный массовый PUT):
		// панели/каскады видят «групп нет», дисковый конфиг цел. Признак
		// «группы точно были» берем из персистентного: наши каскады в
		// сторе или непустой shadow - процесс-локального флага мало
		// (усечение могло случиться до старта mawg). Пустым чтением
		// shadow не затираем.
		groups, err := e.mt.GroupsWithRules(ctx)
		if err != nil {
			return
		}
		if len(groups) == 0 {
			if len(e.store.Cascades()) > 0 {
				e.store.LogEvent("magitrickle", "monitor", "рантайм magitrickle усечён (группы пропали при живом API, каскады есть) - перезапускаю демона, конфиг на диске цел")
				e.healMagitrickle("monitor", time.Minute)
			}
			return
		}
		e.mt.RefreshShadow(ctx)
	}
}

// mtRulesInKernel - у включённых групп MT есть цепочки в mangle. Пустой
// mangle при включённых группах - весь трафик идёт мимо туннелей. Возвращает
// причину, если что-то не так. Ошибка чтения - не вывод: платформа без shell
// или iptables недоступен на мгновение не должны вызывать рестарт.
func (e *Engine) mtRulesInKernel(ctx context.Context) (reason string, bad bool) {
	runner, has := e.backend.(platform.ShellRunner)
	if !has {
		return "", false
	}
	groups, err := e.mt.Groups(ctx)
	if err != nil {
		return "", false
	}
	enabled := 0
	for _, g := range groups {
		if g.Enable {
			enabled++
		}
	}
	if enabled == 0 {
		return "", false
	}
	out, err := runner.RunShell("iptables -t mangle -S 2>/dev/null | grep -c '^-N MT_'", 10*time.Second)
	if err != nil {
		return "", false
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return "", false
	}
	// служебные цепочки (MT_OUTPUT) тоже попадают в счёт: вердикт только по
	// «цепочек меньше, чем включённых групп»
	if n >= enabled {
		return "", false
	}
	return fmt.Sprintf("правил MagiTrickle в ядре нет: цепочек %d при включённых группах %d (файрвол роутера перезагрузился, демону не удалось их восстановить)", n, enabled), true
}

// lanDNSResolves - безобидное имя резолвится на самом роутере, как его
// резолвит клиент локалки. Ловит отвалившееся перенаправление 53 -> 3553 и
// мёртвый DNS-путь целиком, когда сам прокси MT на 3553 ещё отвечает.
func (e *Engine) lanDNSResolves() (reason string, bad bool) {
	addrs, err := lanDNSLookup(lanDNSProbeHost)
	if err != nil || len(addrs) == 0 {
		return fmt.Sprintf("%s не резолвится на роутере (%v): DNS локалки не работает", lanDNSProbeHost, err), true
	}
	return "", false
}

// lanDNSProbeHost - безобидное имя для DNS-пробы LAN-пути.
const lanDNSProbeHost = "ya.ru"

// lanDNSLookup - резолвер LAN-пробы; тесты подменяют, чтобы не зависеть
// от сети машины разработчика.
var lanDNSLookup = net.LookupIP

// mtDNSAlive - DNS-проба UDP-запросом к DNS-прокси MT (127.0.0.1:3553).
// Ответ любой длины = прокси жив; таймаут/ошибка = листенер мёртв.
func (e *Engine) mtDNSAlive() bool {
	q := []byte{
		0x1a, 0x2b, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x01, 'a', 0x00, 0x00, 0x01, 0x00, 0x01,
	}
	c, err := net.DialTimeout("udp", "127.0.0.1:3553", time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write(q); err != nil {
		return false
	}
	buf := make([]byte, 512)
	n, err := c.Read(buf)
	return err == nil && n >= 12
}

func (e *Engine) suspendGroups(p store.Pool) {
	if e.mt == nil {
		e.store.LogEvent(p.Name, "magitrickle", "client unavailable, groups not touched")
		return
	}
	// WAN-гейт: при мёртвом провайдере откат в direct бессмысленен,
	// Suspension переносится на тик, когда интернет вернется.
	if e.wanDown() {
		e.store.MutateState(p.Name, func(s *store.PoolState) {
			s.SuspendPending = true
		})
		e.store.LogEvent(p.Name, "fallback", "провайдер без интернета, откат групп отложен")
		return
	}
	bundled := e.bundleGroupIDs()
	dev := p.DeviceName()
	var disabled []string
	degraded := map[string]store.DegradedGroup{}
	err := e.applyGroupChanges(p.Name, func(groups []magitrickle.Group) bool {
		changed := false
		for i := range groups {
			g := &groups[i]
			if g.Interface != dev || !g.Enable || bundled[g.ID] {
				continue
			}
			pol := e.store.GroupPolicy(g.ID)
			switch {
			case pol.OnDead == store.PolicyIface && pol.Iface != "" && pol.Iface != dev:
				move, last := e.v6Failover(pol.Iface, *g)
				if !move {
					continue
				}
				if last {
					e.logLastChance(p.Name, pol.Iface, *g)
				}
				degraded[g.ID] = store.DegradedGroup{OrigIface: g.Interface, Mode: store.PolicyIface + ":" + pol.Iface}
				g.Interface = pol.Iface
				changed = true
			default:
				g.Enable = false
				disabled = append(disabled, g.ID)
				changed = true
			}
		}
		return changed
	})
	if err != nil || (len(disabled) == 0 && len(degraded) == 0) {
		return
	}
	e.store.MutateState(p.Name, func(s *store.PoolState) {
		s.DisabledGroups = append(s.DisabledGroups, disabled...)
		s.SuspendPending = false
	})
	if len(disabled) > 0 {
		e.store.LogEvent(p.Name, "magitrickle", "disabled groups: "+fmt.Sprint(disabled))
	}
	if len(degraded) > 0 {
		e.store.MutateDegraded(func(m map[string]store.DegradedGroup) {
			for id, d := range degraded {
				m[id] = d
			}
		})
		e.store.LogEvent(p.Name, "policy", "группы уведены по политике: "+fmt.Sprint(keysOf(degraded)))
	}
}

func keysOf(m map[string]store.DegradedGroup) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func (e *Engine) rebindGroups(p store.Pool, targetDevice string) {
	if e.mt == nil {
		e.store.LogEvent(p.Name, "magitrickle", "client unavailable, groups not rebound")
		return
	}
	dev := p.DeviceName()
	var rebound []string
	degraded := map[string]store.DegradedGroup{}
	err := e.applyGroupChanges(p.Name, func(groups []magitrickle.Group) bool {
		changed := false
		for i := range groups {
			g := &groups[i]
			if g.Interface != dev {
				continue
			}
			pol := e.store.GroupPolicy(g.ID)
			if g.Enable {
				if pol.OnDead == store.PolicyIface && pol.Iface != "" && pol.Iface != dev {
					move, last := e.v6Failover(pol.Iface, *g)
					if !move {
						continue
					}
					if last {
						e.logLastChance(p.Name, pol.Iface, *g)
					}
					degraded[g.ID] = store.DegradedGroup{OrigIface: g.Interface, Mode: store.PolicyIface + ":" + pol.Iface}
					g.Interface = pol.Iface
					changed = true
					continue
				}
			}
			move, last := e.v6Failover(targetDevice, *g)
			if !move {
				continue
			}
			if last {
				e.logLastChance(p.Name, targetDevice, *g)
			}
			g.Interface = targetDevice
			rebound = append(rebound, g.ID)
			changed = true
		}
		return changed
	})
	if err != nil || (len(rebound) == 0 && len(degraded) == 0) {
		return
	}
	if len(degraded) > 0 {
		e.store.MutateDegraded(func(m map[string]store.DegradedGroup) {
			for id, d := range degraded {
				m[id] = d
			}
		})
		e.store.LogEvent(p.Name, "policy", "группы уведены по политике: "+fmt.Sprint(keysOf(degraded)))
	}
	e.store.MutateState(p.Name, func(s *store.PoolState) {
		s.ReboundGroups = append(s.ReboundGroups, rebound...)
	})
	e.store.LogEvent(p.Name, "magitrickle", "groups rebound to "+targetDevice+": "+fmt.Sprint(rebound))
}

// degStaleCycles - сколько домашних циклов флаг degraded может указывать
// на несуществующий исходный интерфейс, прежде чем сбросится.
const degStaleCycles = 3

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
// политика поставит новый флаг при следующем фейловере.
func (e *Engine) clearStaleDegraded() {
	degraded := e.store.DegradedGroups()
	if len(degraded) == 0 {
		e.degStaleMiss = nil
		return
	}
	known := map[string]bool{}
	for _, p := range e.store.Pools() {
		if d := p.DeviceName(); d != "" {
			known[d] = true
		}
	}
	slots, slotsErr := e.backend.Slots()
	tunnels, tunnelsErr := e.backend.SysTunnels()
	if slotsErr != nil && tunnelsErr != nil {
		// перечисление недоступно - обвинять флаги нельзя
		return
	}
	for _, sl := range slots {
		known[sl.Device] = true
	}
	for _, sl := range tunnels {
		known[sl.Device] = true
	}
	missing := map[string]bool{}
	for id, d := range degraded {
		if !known[d.OrigIface] {
			missing[id] = true
		}
	}
	if len(missing) == 0 {
		e.degStaleMiss = nil
		return
	}
	var dropped []string
	for id := range missing {
		e.degStaleMiss[id]++
		if e.degStaleMiss[id] >= degStaleCycles {
			dropped = append(dropped, id)
		}
	}
	if len(dropped) == 0 {
		return
	}
	e.store.MutateDegraded(func(m map[string]store.DegradedGroup) {
		for _, id := range dropped {
			delete(m, id)
			delete(e.degStaleMiss, id)
		}
	})
	for _, id := range dropped {
		e.store.LogEvent("policy", "degraded", "группа "+id+": флаг degraded указывал на несуществующий интерфейс "+degraded[id].OrigIface+" - сброшен, политика снова работает")
	}
}

// restoreReboundGroups - true, когда возвращать больше нечего.
func (e *Engine) restoreReboundGroups(p store.Pool) bool {
	st := e.store.State(p.Name)
	if len(st.ReboundGroups) == 0 {
		return true
	}
	if e.mt == nil {
		e.store.MutateState(p.Name, func(s *store.PoolState) {
			s.ReboundGroups = nil
		})
		return true
	}
	dev := p.DeviceName()
	restore := map[string]bool{}
	for _, id := range st.ReboundGroups {
		restore[id] = true
	}
	var restored, pending []string
	err := e.applyGroupChanges(p.Name, func(groups []magitrickle.Group) bool {
		changed := false
		for i := range groups {
			g := &groups[i]
			if !restore[g.ID] || g.Interface == dev {
				continue
			}
			move, last := e.v6Restore(dev, g.Interface, *g)
			if !move {
				pending = append(pending, g.ID)
				continue
			}
			if last {
				e.logLastChance(p.Name, dev, *g)
			}
			g.Interface = dev
			restored = append(restored, g.ID)
			changed = true
		}
		return changed
	})
	if err != nil {
		return false
	}
	e.store.MutateState(p.Name, func(s *store.PoolState) {
		s.ReboundGroups = pending
	})
	if len(restored) > 0 {
		e.store.LogEvent(p.Name, "magitrickle", "groups rebound back to "+dev+": "+fmt.Sprint(restored))
	}
	return len(pending) == 0
}

// checkGroupPolicies: политики групп на внешних интерфейсах и страховка
// для групп пулов (ручной down, отложенный при мёртвом WAN откат), плюс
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

func (e *Engine) checkGroupPolicies() {
	if e.mt == nil {
		return
	}
	e.clearStaleDegraded()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, pool := range e.store.Pools() {
		st := e.store.State(pool.Name)
		if st.Mode == store.ModeFallback && st.SuspendPending && !e.wanDown() {
			e.store.LogEvent(pool.Name, "fallback", "провайдер ожил, продолжаю откат групп")
			e.suspendGroups(pool)
		}
	}

	// пере-резолюция доменов каскадов раз в 300с - на нечётных домашних
	// тиках (в паре с политиками, не с бандлами: houseworkRefreshDNS)
	if e.casc != nil && houseworkRefreshDNS(e.tickN) {
		e.casc.RefreshDNS(ctx)
	}

	groups, err := e.mt.GroupsWithRules(ctx)
	if err != nil {
		return
	}
	degraded := e.store.DegradedGroups()
	// автопилот привязки - до политик и до раннего return на тихих
	// тиках, на КОПИИ среза: приостановка не должна прятать v6-цели от
	// policy-фейловера (он обязан видеть непригодный интерфейс)
	auto := make([]magitrickle.Group, len(groups))
	copy(auto, groups)
	e.bindingAutopilot(auto)
	relevant := map[string]bool{}
	for _, g := range groups {
		if !e.store.GroupPolicy(g.ID).Default() {
			if dg, ok := degraded[g.ID]; ok {
				relevant[dg.OrigIface] = true
			} else {
				relevant[g.Interface] = true
			}
		}
	}
	health := map[string]bool{}
	samples := map[string]*probeCacheEntry{}
	for _, pool := range e.store.Pools() {
		st := e.store.State(pool.Name)
		// не проверенный с момента старта пул не обвиняем
		if !st.LastCheck.IsZero() {
			health[pool.DeviceName()] = e.poolServing(pool, st)
		}
	}
	if slots, err := e.backend.Slots(); err == nil {
		for _, sl := range slots {
			if !relevant[sl.Device] {
				continue
			}
			if _, ok := health[sl.Device]; ok {
				continue
			}
			ok := sl.LinkUp
			if ok {
				if probe := e.store.IfaceProbe(sl.Device); probe != nil {
					c := e.deviceProbe(sl.Device, *probe)
					ok = c.healthy()
					samples[sl.Device] = c
				} else {
					ok = sl.Connected
					if !ok {
						hs := e.backend.IfaceHandshake(sl.Device)
						ok = hs >= 0 && hs < 180
					}
				}
			}
			health[sl.Device] = ok
		}
	}

	cycles := e.store.Settings()
	pending := map[string]store.DegradedGroup{}
	type action struct {
		disable, enable bool
		iface           string
		clearDeg        bool
	}
	acts := map[string]action{}
	for i := range groups {
		g := groups[i]
		pol := e.store.GroupPolicy(g.ID)
		if pol.Default() {
			continue
		}
		dg, wasDegraded := degraded[g.ID]
		dev := g.Interface
		if wasDegraded {
			dev = dg.OrigIface
		}
		if sample := samples[dev]; sample != nil {
			if e.polSamples[g.ID] == sample && dg.Mode != "direct-pending" {
				continue
			}
			e.polSamples[g.ID] = sample
		} else {
			delete(e.polSamples, g.ID)
		}
		if wasDegraded {
			e.polFails[g.ID] = 0
			if dg.Mode == "direct-pending" {
				if !e.wanDown() && g.Enable {
					acts[g.ID] = action{disable: true}
					pending[g.ID] = store.DegradedGroup{OrigIface: dg.OrigIface, Mode: store.PolicyDirect}
				}
				continue
			}
			origHealthy, known := e.groupInterfaceHealth(g, dg.OrigIface, health)
			if !known || !origHealthy {
				e.polOks[g.ID] = 0
			}
			// флаг degraded устарел (группа уже на исходнике): без этой ветки
			// группа ждёт "восстановления" вечно и выпадает из политик.
			// Исходник нездоров - сразу переключаем, иначе снимаем флаг.
			if dg.Mode == store.PolicyIface && g.Interface == dg.OrigIface {
				if known && !origHealthy && pol.OnDead == store.PolicyIface &&
					pol.Iface != "" && pol.Iface != g.Interface && g.Enable {
					if move, last := e.v6Failover(pol.Iface, g); move {
						if last {
							e.logLastChance("policy", pol.Iface, g)
						}
						// clearDeg нельзя: pending ниже вернёт флаг (иначе
						// потерялся бы обратный возврат на исходник)
						acts[g.ID] = action{iface: pol.Iface}
						pending[g.ID] = store.DegradedGroup{OrigIface: dg.OrigIface, Mode: store.PolicyIface}
					}
				} else {
					acts[g.ID] = action{clearDeg: true}
				}
				continue
			}
			if !known || !origHealthy {
				continue
			}
			// возврат на исходник - с двухцикловой выдержкой, чтобы
			// лоскочущий вокруг порога интерфейс не дёргал группы
			e.polOks[g.ID]++
			if e.polOks[g.ID] < cycles.PolicyRestoreCycles {
				continue
			}
			if dg.Mode == store.PolicyDirect {
				if !g.Enable {
					acts[g.ID] = action{enable: true, clearDeg: true}
				} else {
					pending[g.ID] = store.DegradedGroup{OrigIface: dg.OrigIface, Mode: store.PolicyDirect}
				}
			} else if g.Interface != dg.OrigIface {
				acts[g.ID] = action{iface: dg.OrigIface, clearDeg: true}
			}
			continue
		}
		healthy, known := e.groupInterfaceHealth(g, g.Interface, health)
		if !known || healthy {
			e.polFails[g.ID] = 0
			e.polOks[g.ID] = 0
			continue
		}
		e.polOks[g.ID] = 0
		e.polFails[g.ID]++
		if e.polFails[g.ID] < cycles.PolicyFailCycles {
			continue
		}
		switch pol.OnDead {
		case store.PolicyDirect:
			if e.wanDown() {
				pending[g.ID] = store.DegradedGroup{OrigIface: g.Interface, Mode: "direct-pending"}
				continue
			}
			if g.Enable {
				acts[g.ID] = action{disable: true}
				pending[g.ID] = store.DegradedGroup{OrigIface: g.Interface, Mode: store.PolicyDirect}
			}
		case store.PolicyIface:
			if pol.Iface != "" && pol.Iface != g.Interface && g.Enable {
				if move, last := e.v6Failover(pol.Iface, g); move {
					if last {
						e.logLastChance("policy", pol.Iface, g)
					}
					acts[g.ID] = action{iface: pol.Iface}
					pending[g.ID] = store.DegradedGroup{OrigIface: g.Interface, Mode: store.PolicyIface}
				}
			}
		}
	}
	if len(acts) == 0 {
		if len(pending) > 0 {
			e.store.MutateDegraded(func(m map[string]store.DegradedGroup) {
				for id, d := range pending {
					m[id] = d
				}
			})
		}
		return
	}
	err = e.applyGroupChanges("policy", func(gs []magitrickle.Group) bool {
		changed := false
		for i := range gs {
			a, ok := acts[gs[i].ID]
			if !ok {
				continue
			}
			if a.disable && gs[i].Enable {
				gs[i].Enable = false
				changed = true
			}
			if a.enable && !gs[i].Enable {
				gs[i].Enable = true
				changed = true
			}
			if a.iface != "" && gs[i].Interface != a.iface {
				gs[i].Interface = a.iface
				changed = true
			}
		}
		return changed
	})
	if err != nil {
		return
	}
	e.store.MutateDegraded(func(m map[string]store.DegradedGroup) {
		for id, d := range pending {
			m[id] = d
		}
		for id, a := range acts {
			if a.clearDeg {
				delete(m, id)
			}
		}
	})
	for id, a := range acts {
		if a.disable {
			e.store.LogEvent("policy", "degrade", "группа "+id+" уведена в direct: основной интерфейс умер")
		}
		if a.enable {
			e.store.LogEvent("policy", "restore", "группа "+id+" вернулась в direct")
		}
		if a.iface != "" {
			e.store.LogEvent("policy", "degrade", "группа "+id+" переписана на "+a.iface)
		}
	}

	// автопилот привязки - ПОСЛЕ политик, по свежему снапшоту: фейловер
	// по живым v6-целям обязан отработать раньше приостановки, иначе
	// приостановка убивает сигнал «цели без v6» и политика не срабатывает
}

// restoreDegraded возвращает политики-группы на исходный интерфейс,
// когда основной ожил. true - возвращать больше нечего.
func (e *Engine) restoreDegraded(dev string) bool {
	degraded := e.store.DegradedGroups()
	var ids []string
	for id, d := range degraded {
		if d.OrigIface == dev && d.Mode != "direct" && d.Mode != "direct-pending" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return true
	}
	restore := map[string]store.DegradedGroup{}
	for _, id := range ids {
		restore[id] = degraded[id]
	}
	restored := map[string]bool{}
	found := map[string]bool{}
	err := e.applyGroupChanges("policy", func(groups []magitrickle.Group) bool {
		changed := false
		for i := range groups {
			d, ok := restore[groups[i].ID]
			if !ok {
				continue
			}
			found[groups[i].ID] = true
			if groups[i].Interface == d.OrigIface {
				restored[groups[i].ID] = true
				continue
			}
			move, last := e.v6Restore(d.OrigIface, groups[i].Interface, groups[i])
			if !move {
				continue
			}
			if last {
				e.logLastChance("policy", d.OrigIface, groups[i])
			}
			groups[i].Interface = d.OrigIface
			restored[groups[i].ID] = true
			changed = true
		}
		return changed
	})
	if err != nil {
		return false
	}
	for _, id := range ids {
		if !found[id] {
			restored[id] = true
		}
	}
	e.store.MutateDegraded(func(m map[string]store.DegradedGroup) {
		for id := range restored {
			delete(m, id)
		}
	})
	if len(restored) > 0 {
		e.store.LogEvent("policy", "restore", "основной интерфейс ожил, группы вернулись на "+dev)
	}
	return len(restored) == len(ids)
}

// restorePoolGroups - пул ожил: выключенные и перевязанные при фоллбэке
// группы и группы политик возвращаются на него. true - вернулись все.
func (e *Engine) restorePoolGroups(p store.Pool) bool {
	return e.restoreGroups(p, e.store.State(p.Name)) &&
		e.restoreReboundGroups(p) && e.restoreDegraded(p.DeviceName())
}

// restoreIfConfirmed - группы возвращаются на пул после подтверждения
// туннеля, а не в момент применения: иначе нерабочий туннель после каждого
// кулдауна ненадолго забирает их. MT не ответил - повтор на следующей
// проверке.
func (e *Engine) restoreIfConfirmed(p store.Pool) {
	if st := e.store.State(p.Name); !st.RestorePending || !st.Confirmed {
		return
	}
	if e.restorePoolGroups(p) {
		e.store.MutateState(p.Name, func(s *store.PoolState) {
			s.RestorePending = false
		})
	}
}

func (e *Engine) restoreGroups(p store.Pool, s *store.PoolState) bool {
	if len(s.DisabledGroups) == 0 {
		return true
	}
	if e.mt == nil {
		e.store.MutateState(p.Name, func(s2 *store.PoolState) {
			s2.DisabledGroups = nil
		})
		return true
	}
	enable := map[string]bool{}
	for _, id := range s.DisabledGroups {
		enable[id] = true
	}
	var restored, pending []string
	err := e.applyGroupChanges(p.Name, func(groups []magitrickle.Group) bool {
		changed := false
		for i := range groups {
			g := &groups[i]
			if !enable[g.ID] || g.Enable {
				continue
			}
			move, last := e.v6Failover(p.DeviceName(), *g)
			if !move {
				pending = append(pending, g.ID)
				continue
			}
			if last {
				e.logLastChance(p.Name, p.DeviceName(), *g)
			}
			g.Enable = true
			restored = append(restored, g.ID)
			changed = true
		}
		return changed
	})
	if err != nil {
		return false
	}
	e.store.MutateState(p.Name, func(s2 *store.PoolState) {
		s2.DisabledGroups = pending
	})
	if len(restored) > 0 {
		e.store.LogEvent(p.Name, "magitrickle", "enabled groups: "+fmt.Sprint(restored))
	}
	return len(pending) == 0
}
