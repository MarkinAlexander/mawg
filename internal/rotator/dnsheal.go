package rotator

// Самолечение апстримов dns-proxy MT (слово владельца 27.12): проба 3553
// различает мёртвые листенеры (рестарт, mtmonitor.go) и молчащие апстримы
// - рестарт в этом случае бессмыслен и жёг бюджет 6/час впустую (кейс
// прод-Кинетика 27.12: список только из DoT/DoH на имена, все молчат).
// Лечение - дописать в конец списка страховые простые UDP-серверы через
// живой API форка: PUT /api/v1/dns/upstreams применяется горячо, форк сам
// сохраняет конфиг. Список никогда не переупорядочивается и не
// сокращается. 127-док.

import (
	"context"
	"net"
	"strings"
	"time"
)

// dnsFallbackUpstreams - страховые серверы: простой UDP без бутстрапа
// имён и TLS-рукопожатий, чинит любой из трёх отказов DoT/DoH-списка
// (имя, TLS, фильтрация сервера). Разные провайдеры.
var dnsFallbackUpstreams = []string{"8.8.8.8", "1.1.1.1"}

// mtUpHealAfter - с какого прохода подряд лечим: транзиент сети не должен
// сразу править список (монитор тикает раз в минуту).
const mtUpHealAfter = 3

// mtUpHealEvery - кулдаун самолечения: не пилим список каждым проходом,
// при упорном молчании в журнале остаётся одна строка в час.
const mtUpHealEvery = time.Hour

// noteDnsUpstreamsDead - проход монитора поймал молчащих апстримов:
// счётчик подряд, журнал о факте один раз, лечение по порогу и кулдауну.
// Пока кулдаун правки списка активен, а проба всё молчит - сверка с
// health-снимком форка: живые по его мнению апстримы при молчащей пробе
// означают клин обработки (кейс прод-Кинетика 27.12: после дописки
// страховых обмен не пошёл, TCP-dial жив, слушатели не отвечали) - такой
// клин лечится только рестартом демона, иначе час тишины при мёртвом
// DNS через MT.
func (e *Engine) noteDnsUpstreamsDead() {
	e.mtStateMu.Lock()
	e.mtUpDeadStreak++
	first := e.mtUpDeadStreak == 1
	due := e.mtUpDeadStreak >= mtUpHealAfter && e.now().Sub(e.mtUpHealAt) >= mtUpHealEvery
	wedge := !due && e.mtUpDeadStreak >= mtUpHealAfter
	if due {
		// кулдаун тикает с момента попытки, удачной или нет: сорванный
		// PUT не превращается в шторм правок списка
		e.mtUpHealAt = e.now()
	}
	e.mtStateMu.Unlock()
	if first {
		e.store.LogEvent("dns", "selfheal", "апстримы dns-proxy MT не отвечают - TCP-порт жив, обмена нет: рестарт не поможет, включаю самолечение списка")
	}
	if due {
		e.healDnsUpstreams()
		return
	}
	if wedge {
		e.restartIfUpstreamsAlive()
	}
}

// noteDnsUpstreamsOK - UDP-ответ получен, счётчик мёртвых проходов в ноль.
func (e *Engine) noteDnsUpstreamsOK() {
	e.mtStateMu.Lock()
	e.mtUpDeadStreak = 0
	e.mtStateMu.Unlock()
}

// restartIfUpstreamsAlive - рестарт демона, когда health-снимок форка
// считает хотя бы один апстрим живым, а проба через 3553 молчит: живой
// апстрим при молчащей обработке = клин, рестарт - единственное лечение
// (сверка с проверкой листенеров: dial при клине проходит, потому
// mtDNSClassify не отличит клин от мёртвых апстримов). Рестарты гуляют
// через общий кулдаун и кап healMagitrickle - шторм невозможен.
func (e *Engine) restartIfUpstreamsAlive() {
	if e.mt == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := e.mt.DnsUpstreams(ctx)
	if err != nil {
		return // старый MT без API - считаем апстримы мёртвыми
	}
	for _, u := range st.Upstreams {
		if u.Alive {
			e.store.LogEvent("dns", "selfheal", "проба через MT молчит, но health форка показывает живые апстримы - заклинена обработка, перезапускаю демона")
			e.healMagitrickle("dnsheal", time.Minute)
			return
		}
	}
}

// healDnsUpstreams - одна попытка: прочитать живой список апстримов,
// дописать недостающие страховые, записать.
func (e *Engine) healDnsUpstreams() {
	if e.mt == nil {
		return
	}
	// режим «напрямую»: MT-апстримы подменены на резолвер роутера
	// (dnsmanaged.go applyRouterUpstream) - список не наш, не трогаем
	if v := e.store.DnsRouting(); v != nil && !*v {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := e.mt.DnsUpstreams(ctx)
	if err != nil {
		e.store.LogEvent("dns", "selfheal", "самолечение апстримов: список не читается - нужен MagiTrickle 0.8.2-rev8+, обновите MT ("+err.Error()+")")
		return
	}
	cur := make([]string, 0, len(st.Upstreams)+len(dnsFallbackUpstreams))
	for _, u := range st.Upstreams {
		if u.Address != "" {
			cur = append(cur, u.Address)
		}
	}
	var added []string
	for _, fb := range dnsFallbackUpstreams {
		if containsPlainUpstream(cur, fb) {
			continue
		}
		cur = append(cur, fb)
		added = append(added, fb)
	}
	if len(added) == 0 {
		e.store.LogEvent("dns", "selfheal", "апстримы MT всё ещё не отвечают, страховые серверы уже в списке - смотрите пробы DNS в панели")
		return
	}
	if err := e.mt.SetDnsUpstreams(ctx, cur, nil); err != nil {
		e.store.LogEvent("dns", "selfheal", "самолечение не удалось: "+err.Error())
		return
	}
	e.store.SetDnsAutoUpstreams(autoMerge(e.store.DnsAutoUpstreams(), added))
	e.store.LogEvent("dns", "selfheal", "апстримы MT не отвечали - дописал страховые "+strings.Join(added, ", ")+" (простой UDP, в конец списка)")
}

// containsPlainUpstream - есть ли в списке простой UDP-апстрим с тем же
// адресом (порт 53 или пустой). Схемные записи (tls://, https://) не
// считаются дублем: их отказ не чинится UDP-сервером по тому же имени.
func containsPlainUpstream(list []string, addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	for _, e := range list {
		if strings.Contains(e, "://") {
			continue
		}
		h, p, err := net.SplitHostPort(e)
		if err != nil {
			h, p = e, ""
		}
		if h == host && (p == "53" || p == "") {
			return true
		}
	}
	return false
}

// autoMerge - маркер страховых в сторе: только то, чего ещё нет.
func autoMerge(cur, added []string) []string {
	seen := make(map[string]struct{}, len(cur)+len(added))
	for _, a := range cur {
		seen[a] = struct{}{}
	}
	for _, a := range added {
		if _, ok := seen[a]; !ok {
			seen[a] = struct{}{}
			cur = append(cur, a)
		}
	}
	return cur
}
