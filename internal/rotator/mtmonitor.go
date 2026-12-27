package rotator

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"mawg/internal/platform"
)

// Монитор MagiTrickle. Прод 21.12, 13:20: MT убит, журнал mawg пуст пять
// минут - основной цикл движка был заморожен (проход наборов стоял в очереди
// за чекером Telegram), и монитор, живший внутри этого цикла, до демона не
// дошёл вовсе. Слово владельца: спасатель не стоит в очереди за тем, что он
// обязан чинить - монитор ходит в собственной горутине, как чекер Telegram.

// mtMonitorEvery - период монитора. Var: тесты ужимают.
var mtMonitorEvery = time.Minute

// mtMonitorHard - потолок одного прохода: с запасом на рестарт демона
// (restart 60с + жёсткая остановка 20с + start 60с и чтения pid). Зависший
// сверх потолка проход бросается, следующий тик приходит по расписанию;
// брошенный проход безвреден - состояние монитора под mtStateMu, рестарты
// ограничены кулдауном и капом.
var mtMonitorHard = 3 * time.Minute

// mtMonitorCtx - бюджет проверок прохода без рестарта: API, правила в ядре,
// DNS и чтение групп.
const mtMonitorCtx = 45 * time.Second

func (e *Engine) mtMonitorLoop(ctx context.Context) {
	t := time.NewTicker(mtMonitorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.mtMonitorPass()
		}
	}
}

// mtMonitorPass - один проход под потолком времени.
func (e *Engine) mtMonitorPass() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.monitorMagitrickle()
	}()
	select {
	case <-done:
	case <-time.After(mtMonitorHard):
		e.store.LogEvent("magitrickle", "monitor", "проход монитора не уложился в потолок и прерван - продолжаю по расписанию")
	}
}

// magitrickle падает сам по себе; раз в тик проверяем живость и поднимаем,
// если работал и умер. Заодно подтягиваем в тень правки из его UI, если
// список не усечён.
func (e *Engine) monitorMagitrickle() {
	if e.mt == nil {
		return
	}
	actx, acancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer acancel()
	if !e.mt.Available(actx) {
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
		ctx, cancel := context.WithTimeout(context.Background(), mtMonitorCtx)
		defer cancel()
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
		if reason, bad := e.lanDNSResolves(ctx); bad {
			e.store.LogEvent("magitrickle", "monitor", reason+" - перезапускаю демона")
			e.healMagitrickle("monitor", time.Minute)
			return
		}
		// DNS-проба через MT: клин save-пути MT (прод-Кинетик 18-19.12,
		// 127-док) убивал DNS-листенеры 3553 при живом API - LAN DNS стоял,
		// а mawg считал MT здоровым (API-пинг проходил) и не рестартил.
		// Классификация трёхслойная, как супервизор форка (dns_watch.go):
		// мёртвые листенеры - рестарт; молчащие апстримы - рестарт
		// бессмыслен и жёг бюджет 6/час впустую (кейс прод-Кинетика 27.12,
		// список только из DoT/DoH), вместо рестарта - самолечение списка
		// (dnsheal.go, слово владельца 27.12 вместо митигации 19.12
		// «мёртвый DNS = нездоровый MT»)
		switch st := mtDNSClassify(); st {
		case mtDNSUpstreamsDead:
			e.noteDnsUpstreamsDead()
			return
		case mtDNSListenersDead:
			e.store.LogEvent("magitrickle", "monitor", "DNS-проба через MT не ответила - DNS-листенеры мертвы при живом API, перезапускаю демона")
			e.healMagitrickle("monitor", time.Minute)
			return
		case mtDNSUDPOnly:
			e.store.LogEvent("magitrickle", "monitor", "DNS-проба через MT не ответила - UDP-листенер мёртв при живом TCP, перезапускаю демона")
			e.healMagitrickle("monitor", time.Minute)
			return
		default:
			e.noteDnsUpstreamsOK()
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
// Резолвер с ctx: зависший lookup не подвешивает проход монитора.
func (e *Engine) lanDNSResolves(ctx context.Context) (reason string, bad bool) {
	addrs, err := lanDNSLookup(ctx, lanDNSProbeHost)
	if err != nil || len(addrs) == 0 {
		return fmt.Sprintf("%s не резолвится на роутере (%v): DNS локалки не работает", lanDNSProbeHost, err), true
	}
	return "", false
}

// lanDNSProbeHost - безобидное имя для DNS-пробы LAN-пути.
const lanDNSProbeHost = "ya.ru"

// lanDNSLookup - резолвер LAN-пробы; тесты подменяют, чтобы не зависеть
// от сети машины разработчика.
var lanDNSLookup = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out, nil
}

// mtDNSProxyAddr - адрес dns-proxy MT для проб монитора.
const mtDNSProxyAddr = "127.0.0.1:3553"

// mtDNSProbeQuery - минимальный DNS-запрос A/имя a (тот же, что у пробы
// супервизора форка).
var mtDNSProbeQuery = []byte{
	0x1a, 0x2b, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 'a', 0x00, 0x00, 0x01, 0x00, 0x01,
}

// mtDNSState - вердикт трёхслойной пробы dns-proxy MT (те же слои, что у
// супервизора форка dns_watch.go): UDP-обмен (жив ли сервис), TCP-dial
// (жив ли слушатель), TCP-обмен (жив ли апстрим).
type mtDNSState int

const (
	mtDNSOK mtDNSState = iota
	// UDP молчит и TCP-порт не отвечает - слушатели погибли
	mtDNSListenersDead
	// TCP-обмен идёт при молчащем UDP - мёртв именно UDP-листенер
	mtDNSUDPOnly
	// TCP-порт принял соединение, обмена нет - молчат апстримы
	mtDNSUpstreamsDead
)

// Пробы вынесены в vars: тесты подменяют, как lanDNSLookup.
var (
	mtDNSUDPProbe    = mtUDPProbe
	mtDNSTCPDial     = mtTCPDial
	mtDNSTCPExchange = mtTCPExchange
)

// mtDNSClassify - короткое замыкание на первом живом слое: живой UDP
// завершает проход без TCP-ходов.
func mtDNSClassify() mtDNSState {
	if mtDNSUDPProbe() {
		return mtDNSOK
	}
	if !mtDNSTCPDial() {
		return mtDNSListenersDead
	}
	if mtDNSTCPExchange() {
		return mtDNSUDPOnly
	}
	return mtDNSUpstreamsDead
}

// mtUDPProbe - UDP-запрос к dns-proxy MT. Ответ любой длины = прокси жив
// (даже SERVFAIL); таймаут/ошибка - слой мёртв.
func mtUDPProbe() bool {
	c, err := net.DialTimeout("udp", mtDNSProxyAddr, time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write(mtDNSProbeQuery); err != nil {
		return false
	}
	buf := make([]byte, 512)
	n, err := c.Read(buf)
	return err == nil && n >= 12
}

// mtTCPDial - слушатель принял соединение; апстримы тут ни при чём
// (супервизор форка: dial успешен и при мёртвых апстримах).
func mtTCPDial() bool {
	c, err := net.DialTimeout("tcp", mtDNSProxyAddr, 2*time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// mtTCPExchange - полный DNS-over-TCP обмен (2-байтовый префикс длины):
// слушатель и апстримы живы. Отдельно от dial: молчащие апстримы видны
// только по отсутствию ответа.
func mtTCPExchange() bool {
	c, err := net.DialTimeout("tcp", mtDNSProxyAddr, 2*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(4 * time.Second))
	var lenPref [2]byte
	binary.BigEndian.PutUint16(lenPref[:], uint16(len(mtDNSProbeQuery)))
	if _, err := c.Write(lenPref[:]); err != nil {
		return false
	}
	if _, err := c.Write(mtDNSProbeQuery); err != nil {
		return false
	}
	var rl [2]byte
	if _, err := io.ReadFull(c, rl[:]); err != nil {
		return false
	}
	l := binary.BigEndian.Uint16(rl[:])
	if l < 12 || l > 512 {
		return false
	}
	buf := make([]byte, l)
	_, err = io.ReadFull(c, buf)
	return err == nil
}
