package rotator

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/store"
)

// Чекер telegram-набора: каждая группа набора с Mode telegram выбирает туннель
// сама по MTProto-пробе (инцидент 18.12.2026: DC2 мёртв через tun9, DC4 жив
// через тот же tun9 - обычные пробы слепы). Кандидаты - участники набора в
// их порядке; группа получает туннель первым участником, который довозит все
// её адреса DC. Цели группы - адреса DC внутри её subnet-правил: телефон со
// своим DoH в DNS-путь MT не попадает, работают только статические подсети.
//
// Вариант А (слово владельца 21.12): участника мёртвым признаёт пул
// (memberState: фоллбэк, выключен, не подтверждён), проба Telegram добавляет
// единственный случай смерти - генерически жив, но DC не довозит. Гистерезис
// общий с обычным набором (bundleTrust, failCycles/restoreCycles), своего
// счётчика смерти у чекера нет.

type tgGroup struct {
	targets []string          // адреса DC группы (с портом)
	v6      map[string]string // адрес DC -> v6-цель привязки
	// trust - гистерезис участника, тот же механизм, что у обычного набора
	// (bundleTrust.observe); ключ - туннель
	trust   map[string]*bundleTrust
	matrix  map[string]map[string]MTProtoResult // туннель -> адрес -> вердикт
	note    string                              // причина последнего решения
	noteBad bool                                // note - отказ текущего туннеля: снять при выздоровлении
	stuck   bool                                // событие «никто не довозит» уже написано
	order   []string                            // порядок кандидатов прошлого прохода
}

func (e *Engine) tgGroupOfLocked(id string) *tgGroup {
	st := e.tg[id]
	if st == nil {
		st = &tgGroup{matrix: map[string]map[string]MTProtoResult{}, trust: map[string]*bundleTrust{}}
		e.tg[id] = st
	}
	return st
}

// trustOfLocked - гистерезис туннеля группы; под tgMu.
func (st *tgGroup) trustOfLocked(device string) *bundleTrust {
	tr := st.trust[device]
	if tr == nil {
		tr = &bundleTrust{}
		st.trust[device] = tr
	}
	return tr
}

// TGTargetsOf - адреса DC группы (с портом): проверка режима набора в API.
func TGTargetsOf(g magitrickle.Group) []string { return tgTargets(g) }

// tgTargets - адреса DC внутри subnet-правил группы.
func tgTargets(g magitrickle.Group) []string {
	var addrs []string
	for _, r := range g.Rules {
		if !r.Enable || (r.Type != "subnet" && r.Type != "subnet6") {
			continue
		}
		p, err := netip.ParsePrefix(r.Rule)
		if err != nil {
			continue
		}
		for _, dc := range TelegramDCs() {
			for _, a := range dc.Addresses {
				ip, err := netip.ParseAddr(a)
				if err == nil && p.Contains(ip) && telegramRange(ip) {
					addrs = append(addrs, a)
				}
			}
		}
	}
	sort.Strings(addrs)
	var out []string
	for _, a := range uniqStrings(addrs) {
		out = append(out, net.JoinHostPort(a, "443"))
	}
	return out
}

// tgV6Targets - v6-цели привязки группы: адрес DC (с портом) -> цель без
// порта. Так работает warp: по v4 DC чёрная дыра, по v6-цели живой
// (18.12.2026). Цель - первое включённое правило с источником, куда адрес
// DC попадает.
func tgV6Targets(g magitrickle.Group) map[string]string {
	out := map[string]string{}
	if g.IpOverride == nil {
		return out
	}
	for _, addr := range tgTargets(g) {
		host, _, _ := net.SplitHostPort(addr)
		ip, err := netip.ParseAddr(host)
		if err != nil {
			continue
		}
		for _, r := range g.IpOverride.Rules {
			if r.On != nil && !*r.On {
				continue
			}
			if t, err := netip.ParseAddr(r.Target); err != nil || !t.Is6() || t.Is4In6() {
				continue
			}
			for _, src := range r.Sources {
				if p, err := netip.ParsePrefix(src); err == nil && p.Contains(ip) {
					out[addr] = r.Target
					break
				}
			}
		}
	}
	return out
}

// tgV6Key - адрес v6-цели с портом в матрице.
func tgV6Key(v6 string) string { return net.JoinHostPort(v6, "443") }

func telegramRange(ip netip.Addr) bool {
	for _, r := range TelegramRanges {
		if r.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

func uniqStrings(in []string) []string {
	out := in[:0]
	for i, s := range in {
		if i == 0 || in[i-1] != s {
			out = append(out, s)
		}
	}
	return out
}

// tgCandidates - откуда группа берёт запасные туннели: набор, где она
// состоит (участники по порядку), иначе запасной интерфейс её политики.
// Пусто - переключать некуда, чекер только следит и пишет в журнал.
// Состояние участника - целиком memberState: мёртвым его признаёт пул.
func (e *Engine) tgCandidates(g magitrickle.Group, bundles []store.Bundle, slots []platform.SlotInfo) (members []string, states []MemberState, names map[string]string) {
	names = map[string]string{}
	for _, b := range bundles {
		for _, id := range b.Groups {
			if id != g.ID {
				continue
			}
			for _, m := range b.Members {
				ms := e.memberState(m, slots, e.deviceProbe)
				members = append(members, m)
				states = append(states, ms)
				names[ms.Device] = m
			}
			return
		}
	}
	if p := e.store.GroupPolicy(g.ID); p.OnDead == store.PolicyIface && p.Iface != "" {
		ms := e.memberState(p.Iface, slots, e.deviceProbe)
		return []string{p.Iface}, []MemberState{ms}, map[string]string{ms.Device: p.Iface}
	}
	return nil, nil, names
}

// tgProbe - проба целей группы через один туннель: сначала v4; где v4 мёртв
// и есть v6-цель привязки - проба цели. Маршрута к v6-цели в основной
// таблице нет (релей форка ходит маркой группы в её полити-таблицу), поэтому
// на время пробы ставится маршрут /128 через туннель и снимается.
func (e *Engine) tgProbe(g *magitrickle.Group, st *tgGroup, device string) []MTProtoResult {
	out := mtprotoProbe([]string{device}, st.targets, tgDial, time.Now())
	if !e.tgV6Usable(*g) {
		return out
	}
	dead := map[string]bool{}
	for _, r := range out {
		dead[r.Addr] = r.Verdict != MTProtoAlive
	}
	// одна проба на уникальную цель: у мёртвого кандидата 22 адреса
	// делят 4 v6-цели, по адресу на каждую выходило 44 пробы с таймаутом
	// (30с работы каждый тик, прод 19.12)
	seen := map[string]bool{}
	var v6, unpinned []string
	var undo []func()
	for _, addr := range st.targets {
		t, ok := st.v6[addr]
		if !ok || !dead[addr] || seen[t] {
			continue
		}
		seen[t] = true
		if u := tgRoute6(t, device); u != nil {
			undo = append(undo, u)
			v6 = append(v6, tgV6Key(t))
		} else {
			unpinned = append(unpinned, tgV6Key(t))
		}
	}
	if len(v6) > 0 {
		out = append(out, mtprotoProbe([]string{device}, v6, tgDial, time.Now())...)
	}
	for i := len(undo) - 1; i >= 0; i-- {
		undo[i]()
	}
	for _, key := range unpinned {
		out = append(out, MTProtoResult{Addr: key, Device: device, Verdict: MTProtoError,
			Note: "v6-цель не проверена: маршрут через туннель не поставился"})
	}
	return out
}

// tgRoute6 - маршрут к v6-цели через туннель на время пробы; возвращает
// снятие, nil - маршрут не поставился. Тесты подменяют.
var tgRoute6 = tgPinRoute6

var tgPinMu sync.Mutex

func tgPinRoute6(target, device string) func() {
	tgPinMu.Lock()
	defer tgPinMu.Unlock()
	run := func(args ...string) (string, error) {
		return platform.RunBoundedOutput(exec.Command(args[0], args[1:]...), 5*time.Second)
	}
	// чужой маршрут не трогаем: цель уже идёт через этот туннель - снимать нечего
	if out, _ := run("ip", "-6", "route", "show", "dev", device); routeListed(out, target, device) {
		return func() {}
	}
	if _, err := run("ip", "-6", "route", "replace", target+"/128", "dev", device); err != nil {
		return nil
	}
	return func() {
		tgPinMu.Lock()
		defer tgPinMu.Unlock()
		run("ip", "-6", "route", "del", target+"/128", "dev", device)
	}
}

// routeListed - busybox ip не понимает «show to N exact»: ищем строку цели
// в списке маршрутов устройства (ядровый маршрут пишется без /128).
func routeListed(out, target, device string) bool {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == target && fields[1] == "dev" && fields[2] == device {
			return true
		}
	}
	return false
}

// tgDial - дозвонщик пар; тесты подменяют фейковым DC.
var tgDial = mtprotoDeviceDialer()

// tgHealthy - каждый «DC/роль» группы отвечает: жив хотя бы один адрес
// узла, по v4 или по v6-цели привязки. Мёртвый адрес при живом соседе из
// того же DC - не смерть DC (18.12.2026: .166.121 мёртв, .167.41 жив, оба
// DC2), такой адрес лечится подменой адреса, а не сменой туннеля.
func (st *tgGroup) tgHealthy(res []MTProtoResult) bool {
	aliveUnits := map[string]bool{}
	for _, r := range res {
		if r.Verdict == MTProtoAlive {
			for _, addr := range st.targets {
				if addr == r.Addr || (st.v6[addr] != "" && tgV6Key(st.v6[addr]) == r.Addr) {
					aliveUnits[tgDCUnit(addr)] = true
				}
			}
		}
	}
	seen := false
	for _, addr := range st.targets {
		seen = true
		if !aliveUnits[tgDCUnit(addr)] {
			return false
		}
	}
	return seen
}

// tgV6Usable - путь «v4 -> v6-цель привязки» через туннель имеет смысл:
// привязка включена или снята автопилотом (вернётся при рабочем v6).
// Выключенная вручную привязка цели не проверяет - трафик идёт по v4.
func (e *Engine) tgV6Usable(g magitrickle.Group) bool {
	if g.IpOverride == nil {
		return false
	}
	return g.IpOverride.Enabled || e.store.BindingSuspended()[g.ID]
}

// tgDeadList - мёртвые адреса с вердиктом, для события.
func tgDeadList(res []MTProtoResult) string {
	var parts []string
	for _, r := range res {
		if r.Verdict != MTProtoAlive {
			parts = append(parts, r.Addr+" "+r.Verdict.Text())
		}
	}
	return strings.Join(parts, ", ")
}

// tgRemember - вердикты пар туннеля в матрицу группы; под tgMu.
func (e *Engine) tgRemember(st *tgGroup, device string, res []MTProtoResult) {
	// строка целиком из последней пробы: дозапись оставляла в живом туннеле
	// старые таймауты v6-целей и в панели было «живо 23/26» (прод 20.12)
	row := make(map[string]MTProtoResult, len(res))
	for _, r := range res {
		row[r.Addr] = r
	}
	st.matrix[device] = row
}

// checkTelegram - проход по группам с адресами DC Telegram: каждая сама
// выбирает туннель среди своих кандидатов. Возвращает id управляемых групп
// (общий набор их не трогает - у них свой выбор); переводы применяет сам
// под замком движка, пробы идут без замка. tick=false - ручной запуск:
// решений нет, только оценка текущего туннеля.
func (e *Engine) checkTelegram(bundles []store.Bundle, slots []platform.SlotInfo, tick bool) map[string]bool {
	managed := map[string]bool{}
	if e.mt == nil {
		return managed // чекера нет - группы ведёт набор
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	groups, err := e.mt.GroupsWithRules(ctx)
	if err != nil {
		// MT не читается: группы наборов считаем управляемыми - иначе
		// общий выбор унёс бы их на первого генерически живого участника
		for _, b := range bundles {
			for _, id := range b.Groups {
				managed[id] = true
			}
		}
		return managed
	}
	moves := map[string]string{}
	firstDev := map[string]string{} // набор -> туннель первой его tg-группы
	// под tgMu: панель читает состояния параллельно с домашкой
	e.tgMu.Lock()
	for i := range groups {
		g := &groups[i]
		if !g.Enable || !e.tgWanted(*g) {
			continue
		}
		managed[g.ID] = true
		st := e.tgGroupOfLocked(g.ID)
		if tick && (len(st.targets) == 0 || e.tgTick%10 == 0) {
			st.targets, st.v6 = tgTargets(*g), tgV6Targets(*g)
		}
		if len(st.targets) == 0 {
			// ручная проверка раньше первого тика: целей ещё нет, группа
			// уже управляемая (общий набор её не трогает), решений нет -
			// на проде 19.12 писалось «[пусто] не отвечает»
			continue
		}
		if first := e.tgBundleOf(g.ID, bundles); first != "" && firstDev[first] == "" {
			firstDev[first] = g.Interface
		}
		members, states, names := e.tgCandidates(*g, bundles, slots)
		devices := make([]string, len(states))
		for i, ms := range states {
			devices[i] = ms.Device
		}
		if tgOrderChanged(st, devices) {
			// пользователь правил порядок (состав, позиции) - это прямое
			// указание, ждать полосу живых проб нечего: прошлые отказы
			// участников новому порядку не мешают, первый кандидат выше
			// текущего, который ответит, сразу забирает группу
			// (прод 20.12: tun3 подняли выше tun9, группа осталась на tun9)
			for _, tr := range st.trust {
				tr.fails = 0
			}
		}
		e.tgDecide(g, st, tgCandidateSet{members, states, names}, tick, moves)
		if tick {
			// туннель ушёл из кандидатов - его гистерезис группе не нужен
			live := map[string]bool{}
			for _, d := range devices {
				live[d] = true
			}
			for d := range st.trust {
				if !live[d] {
					delete(st.trust, d)
				}
			}
		}
	}
	if tick {
		// выключенные пользователем группы больше не ведём: состояние
		// снимаем, иначе чип и кандидаты оставались в панели
		for id := range e.tg {
			if !managed[id] {
				delete(e.tg, id)
			}
		}
		e.tgTick++
	}
	e.tgMu.Unlock()
	for name, dev := range firstDev {
		e.store.MutateBundleState(name, func(s *store.BundleState) { s.Member = dev })
	}
	if len(moves) > 0 && tick {
		e.actMu.Lock()
		e.tgApply(moves)
		e.actMu.Unlock()
	}
	e.tgManaged.Store(&managed)
	return managed
}

// tgManagedGroups - группы под чекером для прохода наборов (без проб):
// результат последнего прохода чекера. Читается без tgMu: проход чекера
// держит замок весь марафон проб (минутами), а наборам достаточно кэша.
// Карта под указателем иммутабельна - чекер строит новую на каждый проход.
func (e *Engine) tgManagedGroups() map[string]bool {
	e.tgWaitFirst()
	if p := e.tgManaged.Load(); p != nil {
		return *p
	}
	return nil
}

// tgWaitFirst - пропустить окно старта: один раз за жизнь движка дождаться
// первого прохода чекера, но не дольше tgStartupWait. Пока список пуст,
// набор считает группы набора обычными и уносит группу с адресами DC на
// первого генерически живого участника - мёртвого для Telegram (прод
// 20.12, kinetic23: старт 16:51, группа на proton в 16:52).
//
// Чекер не запущен (тесты без Start) - ждать нечего: канал не закрыт,
// срабатывает таймаут, за это время тесты ужимают его до нуля. Зависший
// чекер не останавливает наборы дольше tgStartupWait.
func (e *Engine) tgWaitFirst() {
	e.tgFirstOnce.Do(func() {
		select {
		case <-e.tgFirst:
		case <-time.After(tgStartupWait):
		}
	})
}

// tgStartupWait - сколько проход наборов ждёт первого прохода чекера.
// Var: тесты ужимают (и обнуляют, когда чекер не запущен).
var tgStartupWait = 20 * time.Second

// tgOrderChanged - порядок кандидатов группы изменился с прошлого прохода
// (пользователь правил набор); запоминает новый порядок.
func tgOrderChanged(st *tgGroup, devices []string) bool {
	same := len(st.order) == len(devices)
	for i := range devices {
		if !same {
			break
		}
		same = st.order[i] == devices[i]
	}
	if same {
		return false
	}
	st.order = append(st.order[:0], devices...)
	return len(st.order) > 0
}

func (e *Engine) tgBundleOf(id string, bundles []store.Bundle) string {
	for _, b := range bundles {
		for _, g := range b.Groups {
			if g == id {
				return b.Name
			}
		}
	}
	return ""
}

// tgCandidateSet - кандидаты группы: участники цепочки и их состояние.
type tgCandidateSet struct {
	members []string
	states  []MemberState
	names   map[string]string // туннель -> имя участника
}

// tgDecide - вердикт текущей пары и решение. Мёртвым участника признаёт
// пул (memberState: фоллбэк, выключен, не подтверждён), проба Telegram
// добавляет единственный случай смерти - генерически жив, но DC не довозит
// (18.12, tun9). Выбор как в обычном наборе: первый доверенный по порядку,
// доказавший DC пробой, забирает группу; текущий держится, пока не набрал
// порог отказов. Текущий туннель вне кандидатов - не возврат (возвращать
// некуда), а обычный перевод к первому доверенному.
func (e *Engine) tgDecide(g *magitrickle.Group, st *tgGroup, c tgCandidateSet, tick bool, moves map[string]string) {
	cur := g.Interface
	res := e.tgProbe(g, st, cur)
	e.tgRemember(st, cur, res)
	// v4-провал несовместим с «живым»: v6-цели закрывают юниты и без
	// того маскируют полностью мёртвый v4 (прод 21.12 вечер: tun9 с 0/22
	// живого v4 держал telegram, ПК отваливались). Удержание и выбор цели
	// требуют живого v4; v6-only путь - только когда v4 нет ни у кого
	// (кейс warp 18.12: лучше v6-телефон, чем ничего)
	alive := st.tgHealthy(res) && !tgV4Dead(res)
	deadNow := tgDeadList(res)
	if alive && st.noteBad {
		// заметка об отказе живёт до выздоровления: ветка возврата к
		// приоритетному её не трогала, и в панели «отвечает» стояло рядом
		// со списком таймаутов прошлого тика (прод 20.12)
		st.noteBad, st.note = false, ""
	}
	rules := e.healthRules()
	// наблюдения гистерезиса: пул - для каждого участника, вердикт DC -
	// только текущему, его проба свежая. У остальных DC проверяется пробой
	// в момент выбора цели, вслепую отказы не копятся. Дубликаты туннеля
	// (пул и слот на одном устройстве) наблюдением не удваиваются
	if tick {
		seen := map[string]bool{}
		for _, ms := range c.states {
			if seen[ms.Device] {
				continue
			}
			seen[ms.Device] = true
			ok := ms.OK
			if ms.Device == cur {
				ok = ms.OK && alive
			}
			st.trustOfLocked(ms.Device).observe(MemberState{
				Device: ms.Device, OK: ok, Note: ms.Note, Pending: ms.Pending,
				down: ms.down, handshake: ms.handshake, hsAt: ms.hsAt,
			}, rules)
		}
	}
	key := "tg:" + g.Name
	if len(c.members) == 0 {
		// цепочки нет: только сигнал
		if !alive && !st.stuck {
			st.stuck = true
			st.note, st.noteBad = fmt.Sprintf("%s не отвечает через %s, запасного туннеля нет", deadNow, cur), true
			e.store.LogEvent(key, "tg", fmt.Sprintf("группа %s: %s не отвечает через %s - запасного туннеля нет (набор или политика группы), проверьте маршрут",
				g.Name, deadNow, cur))
		} else if alive {
			st.stuck, st.note, st.noteBad = false, "", false
		}
		return
	}
	if !tick {
		return // ручной запуск: решений нет, только оценка текущего
	}
	target, held := "", false
	for _, ms := range c.states {
		dev := ms.Device
		tr := st.trustOfLocked(dev)
		if dev == cur {
			if ms.OK && alive && tr.fails < rules.failCycles {
				target = cur // текущий и есть первый доверенный по порядку
				break
			}
			held = !ms.down && ((ms.OK && alive) || tr.fails < rules.failCycles)
			if held {
				break
			}
			continue
		}
		if ms.OK && tr.fails < rules.failCycles {
			// доля живого v4, а не «все юниты»: у лучшего доступного
			// бывает единичный мёртвый юнит (прод: proton 22/23 при
			// цели-инвалиде tun9 0/22) - требование идеала оставило бы
			// группу на инвалидe
			if e.tgProbeRemember(g, st, dev) && tgV4HalfAlive(tgRow(st, dev, st.targets)) {
				target = dev
				break
			}
			// генерически жив, но DC не довозит (или v4-провал): отказ
			// в зачёт гистерезиса, иначе мёртвый кандидат пробуется каждый тик
			tr.observe(MemberState{Device: dev, OK: false, down: ms.down}, rules)
		}
	}
	if target == "" && !held && tgV4Dead(res) {
		// текущий в полном v4-провале: v6-only кандидат лучше ничего
		// (кейс warp 18.12 - телефон на v6 продолжал работать)
		for _, ms := range c.states {
			if ms.Device == cur || !ms.OK {
				continue
			}
			if e.tgProbeRemember(g, st, ms.Device) {
				target = ms.Device
				break
			}
		}
	}
	switch {
	case target != "" && target != cur:
		moves[g.ID] = target
		st.stuck = false
		st.noteBad = false
		if held {
			st.note = fmt.Sprintf("%s снова довозит - возвращён с %s", target, cur)
			e.store.LogEvent(key, "tg", fmt.Sprintf("группа %s: %s (%s) снова отвечает - возвращаю с %s (%s)",
				g.Name, target, c.names[target], cur, c.names[cur]))
		} else {
			st.note = fmt.Sprintf("%s не отвечал через %s - переведено на %s", deadNow, cur, target)
			e.store.LogEvent(key, "tg", fmt.Sprintf("группа %s: %s через %s (%s) - перевожу на %s (%s)",
				g.Name, deadNow, cur, c.names[cur], target, c.names[target]))
		}
	case alive:
		st.stuck = false
		st.note, st.noteBad = "", false
	case held:
		st.note = fmt.Sprintf("%s через %s: %d/%d отказов", deadNow, cur, st.trustOfLocked(cur).fails, rules.failCycles)
		st.noteBad = true
	default:
		why := deadNow
		if alive {
			why = "пул не считает туннель живым"
		}
		if !st.stuck {
			st.stuck = true
			e.store.LogEvent(key, "tg", fmt.Sprintf("группа %s: %s через %s (%s), живого туннеля среди кандидатов нет - остаётся как есть",
				g.Name, why, cur, c.names[cur]))
		}
		st.note, st.noteBad = fmt.Sprintf("%s через %s, живого туннеля нет", why, cur), true
	}
}

// tgV4HalfAlive - v4-цели живы хотя бы наполовину (v6 не считается:
// его выживание не означает работу v4-клиентов). Порог качества цели.
func tgV4HalfAlive(res []MTProtoResult) bool {
	total, alive := 0, 0
	for _, r := range res {
		host, _, err := net.SplitHostPort(r.Addr)
		if err != nil {
			continue
		}
		a, err := netip.ParseAddr(host)
		if err != nil || !a.Is4() {
			continue
		}
		total++
		if r.Verdict == MTProtoAlive {
			alive++
		}
	}
	return total == 0 || alive*2 >= total
}

// tgV4Dead - полный v4-провал: v4-цели в результате есть, живых среди
// них нет. v6-цели не считаются: их выживание не означает работу v4-клиентов.
func tgV4Dead(res []MTProtoResult) bool {
	hasV4, aliveV4 := false, false
	for _, r := range res {
		host, _, err := net.SplitHostPort(r.Addr)
		if err != nil {
			continue
		}
		a, err := netip.ParseAddr(host)
		if err != nil || !a.Is4() {
			continue
		}
		hasV4 = true
		if r.Verdict == MTProtoAlive {
			aliveV4 = true
		}
	}
	return hasV4 && !aliveV4
}

// tgProbeRemember - проба целей группы через туннель с записью в матрицу;
// false - туннель адресов группы не довозит.
func (e *Engine) tgProbeRemember(g *magitrickle.Group, st *tgGroup, device string) bool {
	res := e.tgProbe(g, st, device)
	e.tgRemember(st, device, res)
	return st.tgHealthy(res)
}

func tgRow(st *tgGroup, device string, targets []string) []MTProtoResult {
	var out []MTProtoResult
	seen := map[string]bool{}
	add := func(key string) {
		if r, ok := st.matrix[device][key]; ok && !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	for _, a := range targets {
		add(a)
		if t := st.v6[a]; t != "" {
			add(tgV6Key(t)) // цель общая у многих адресов - в выдаче одна
		}
	}
	return out
}

// tgApply - перевод групп на выбранные туннели; тень и каскадные хуки ведёт
// applyGroupChanges, как и switchBundle.
func (e *Engine) tgApply(moves map[string]string) {
	err := e.applyGroupChanges("tg", func(groups []magitrickle.Group) bool {
		changed := false
		for i := range groups {
			if d, ok := moves[groups[i].ID]; ok && groups[i].Interface != d {
				groups[i].Interface = d
				changed = true
			}
		}
		return changed
	})
	if err != nil {
		e.store.LogEvent("tg", "tg", "не удалось перевести группы: "+err.Error())
	}
}

// tgWanted - группа содержит включённые subnet-правила с адресами DC
// Telegram и чекер для неё не выключен пользователем: тогда чекер ведёт
// её сам. Детект по подсетям - предложение, а не обязанность: выключенная
// группа возвращается обычным механизмам (набору, политике).
// TGOffered - в правилах группы есть адреса DC Telegram: чекер ей
// предлагается (панель показывает выключатель и чип «чекер выключен»).
func TGOffered(g magitrickle.Group) bool { return len(tgTargets(g)) > 0 }

func (e *Engine) tgWanted(g magitrickle.Group) bool {
	if e.store.GroupPolicy(g.ID).TgCheckOff() {
		return false
	}
	return len(tgTargets(g)) > 0
}

// TGMemberVerdict - сводка по кандидату для панели: довозит ли он адреса
// этой группы.
type TGMemberVerdict struct {
	Member string `json:"member"`
	Device string `json:"device"`
	// ok - все узлы группы живы; unknown - проба через него ещё не шла
	OK      bool            `json:"ok"`
	Unknown bool            `json:"unknown,omitempty"`
	Results []MTProtoResult `json:"results,omitempty"`
}

// TGGroupView - состояние чекера по одной группе.
type TGGroupView struct {
	GroupID string            `json:"groupId"`
	Name    string            `json:"name"`
	Device  string            `json:"device"`
	Alive   bool              `json:"alive"`
	Note    string            `json:"note,omitempty"`
	Members []TGMemberVerdict `json:"members"`
}

// TGViews - снимок чекера для панели по всем группам с адресами DC.
func (e *Engine) TGViews(groups []magitrickle.Group, bundles []store.Bundle) map[string]TGGroupView {
	slots := e.bundleSlots()
	e.tgMu.Lock()
	defer e.tgMu.Unlock()
	out := map[string]TGGroupView{}
	for i := range groups {
		g := &groups[i]
		st := e.tg[g.ID]
		if st == nil || len(st.targets) == 0 {
			continue
		}
		members, states, _ := e.tgCandidates(*g, bundles, slots)
		v := TGGroupView{GroupID: g.ID, Name: g.Name, Device: g.Interface, Note: st.note, Members: []TGMemberVerdict{}}
		v.Alive = st.tgHealthy(tgRow(st, g.Interface, st.targets))
		for j, m := range members {
			mv := TGMemberVerdict{Member: m, Device: states[j].Device, Unknown: true}
			if row := tgRow(st, states[j].Device, st.targets); len(row) > 0 {
				mv.Unknown, mv.OK, mv.Results = false, st.tgHealthy(row), row
			}
			v.Members = append(v.Members, mv)
		}
		out[g.ID] = v
	}
	return out
}
