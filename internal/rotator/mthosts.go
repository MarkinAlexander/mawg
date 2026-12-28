package rotator

// Таблица статических hosts MagiTrickle (форк rev21+). MT перехватывает
// DNS устройств (DNAT 53 -> 3553) и на имена из таблицы отвечает сам,
// раньше резолвера роутера. Таблица - снимок «свой список mawg + записи
// роутера (ip host Keenetic, /etc/hosts OpenWrt)». До кейса 28.12 снимок
// обновлялся только кнопкой «Применить» в «Локальных записях»: скрипт
// переписал ip host, роутер стал отвечать новыми адресами, а устройства
// продолжали получать старые из MT. Теперь mawg ведёт таблицу сам: старт,
// таймер, свои правки записей, кнопка панели и флаг-файл для внешних
// скриптов; PUT - только при расхождении.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"mawg/internal/dnsmgr"
	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/store"
)

// ErrMtHostsUnsupported - MT не запущен, без статических hosts (форк до
// rev21) или не подключён: таблицы нет, синхронизировать нечего. Не провал:
// в журнал не пишется.
var ErrMtHostsUnsupported = errors.New("MagiTrickle не запущен или без статических hosts (нужен форк rev21+)")

// mtHostsCtx - потолок одного прохода (версия, записи роутера, таблица, PUT).
const mtHostsCtx = 30 * time.Second

// mtHostsFailQuiet - сколько неудач подряд уходят в журнал молча: разовый
// сбой чтения (ndmc занят, API MT просел под нагрузкой) событием не
// является - журнал получает устойчивый провал.
const mtHostsFailQuiet = 3

// mtHostsLogNames - сколько пар «имя -> адрес» попадает в строку журнала.
const mtHostsLogNames = 6

// mtHostsFlagPath - флаг-файл для внешних скриптов (писатели ip host):
// `touch /tmp/mawg-dns-resync` - и на ближайшем тике домашки (30с) таблица
// пересобирается из текущих записей роутера. tmpfs: после ребута флага
// нет. Var: тесты уводят во временную папку.
var mtHostsFlagPath = "/tmp/mawg-dns-resync"

// mtHostsState - состояние синхронизации; поля - только под mu.
type mtHostsState struct {
	mu      sync.Mutex
	done    bool   // синхронизация удавалась с последнего провала (или MT её не требует)
	fails   int    // неудач подряд
	lastErr string // текст ошибки, уже записанный в журнал
}

// MtHostsConflict - имя есть и в своём списке, и у роутера с разными
// адресами одной семьи: в таблицу попадают оба, устройство получает их
// вперемешку. Предупреждение в панель и журнал - как разрешить, решает
// владелец (свой список или запись роутера).
type MtHostsConflict struct {
	Name   string `json:"name"`
	Family string `json:"family"`
	Own    string `json:"own"`
	Router string `json:"router"`
}

// MtHostsDiff - сверка таблицы MT с «свои + роутер» по парам имя/адрес.
type MtHostsDiff struct {
	// Stale - пара есть в MT, имя известно своему списку или роутеру,
	// адреса в них нет: устаревшая копия (кейс 28.12: внешний скрипт
	// переписал ip host, в таблице остался прежний адрес).
	Stale []magitrickle.DnsHostPair `json:"stale"`
	// MtOnly - имя в MT есть, у своего списка и роутера его нет вовсе.
	MtOnly []magitrickle.DnsHostPair `json:"mtOnly"`
	// Missing - пары своего списка и роутера, которых в MT нет.
	Missing []magitrickle.DnsHostPair `json:"missing"`
	// Conflicts - свой список против роутера (MtHostsConflict); таблицу
	// не расстраивают, в сверку не входят.
	Conflicts []MtHostsConflict `json:"conflicts"`
}

func (d *MtHostsDiff) empty() bool {
	return len(d.Stale) == 0 && len(d.MtOnly) == 0 && len(d.Missing) == 0
}

// MtHostsStatus - таблица MT глазами панели; ответ ResyncMtHosts - та же
// картина после пересборки.
type MtHostsStatus struct {
	// Capable - MT подключён и умеет статические hosts (rev21+); false -
	// таблицы нет, остальные поля не заполнены.
	Capable bool   `json:"capable"`
	Error   string `json:"error,omitempty"`
	Count   int    `json:"count"`
	// Synced - таблица совпадает с «свои + роутер».
	Synced bool `json:"synced"`
	// Changed - синхронизация сделала PUT; Removed/Added - сколько пар он
	// убрал и добавил (заполнены в ResyncMtHosts).
	Changed bool `json:"changed,omitempty"`
	Removed int  `json:"removed,omitempty"`
	Added   int  `json:"added,omitempty"`
	MtHostsDiff
}

// mtStatus - статус с пустыми (не nil) списками сверки: панель считает
// их длины, null ей ломает рендер.
func mtStatus(capable bool) MtHostsStatus {
	return MtHostsStatus{Capable: capable, MtHostsDiff: mtDiff()}
}

func mtDiff() MtHostsDiff {
	return MtHostsDiff{
		Stale:     []magitrickle.DnsHostPair{},
		MtOnly:    []magitrickle.DnsHostPair{},
		Missing:   []magitrickle.DnsHostPair{},
		Conflicts: []MtHostsConflict{},
	}
}

// mtCanonIP - адрес в форме MT (ip.String()): hosts-файл и ndm могут
// хранить иначе записанный адрес, несовпадение форм - не расхождение.
func mtCanonIP(addr string) string {
	if ip := net.ParseIP(addr); ip != nil {
		return ip.String()
	}
	return addr
}

func mtHostKey(name, addr string) string {
	return strings.ToLower(name) + "/" + mtCanonIP(addr)
}

// mtHostsWant - какой должна быть таблица MT: свой список + записи
// роутера (IPv4 и IPv6 - отдельные записи), без повторов: на Keenetic
// своя запись стоит и в ip host - в таблице она одна.
func mtHostsWant(own []store.DnsHost, router []dnsmgr.HostEntry) []magitrickle.DnsHostPair {
	out := []magitrickle.DnsHostPair{}
	seen := map[string]bool{}
	add := func(name, addr string) {
		if name == "" || addr == "" {
			return
		}
		addr = mtCanonIP(addr)
		key := mtHostKey(name, addr)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, magitrickle.DnsHostPair{Name: strings.ToLower(name), Address: addr})
	}
	for _, h := range own {
		add(h.Name, h.IPv4)
		add(h.Name, h.IPv6)
	}
	for _, e := range router {
		add(e.Name, e.IPv4)
		add(e.Name, e.IPv6)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// mtHostsDiff - сверка таблицы MT (have) с «свои + роутер». Пустая
// сверка - таблица актуальна.
func mtHostsDiff(own []store.DnsHost, router []dnsmgr.HostEntry, have []magitrickle.DnsHostPair) MtHostsDiff {
	d := mtDiff()
	known := map[string]bool{} // имена своего списка и роутера
	for _, h := range own {
		known[strings.ToLower(h.Name)] = true
	}
	routerByFamily := map[string]map[string][]string{} // имя -> семья -> адреса
	for _, e := range router {
		name := strings.ToLower(e.Name)
		known[name] = true
		fams := routerByFamily[name]
		if fams == nil {
			fams = map[string][]string{}
			routerByFamily[name] = fams
		}
		if e.IPv4 != "" {
			fams["ipv4"] = append(fams["ipv4"], mtCanonIP(e.IPv4))
		}
		if e.IPv6 != "" {
			fams["ipv6"] = append(fams["ipv6"], mtCanonIP(e.IPv6))
		}
	}
	want := mtHostsWant(own, router)
	wantSet := make(map[string]bool, len(want))
	for _, p := range want {
		wantSet[mtHostKey(p.Name, p.Address)] = true
	}
	inTable := make(map[string]bool, len(have))
	for _, p := range have {
		key := mtHostKey(p.Name, p.Address)
		inTable[key] = true
		if wantSet[key] {
			continue
		}
		if known[strings.ToLower(p.Name)] {
			d.Stale = append(d.Stale, p)
		} else {
			d.MtOnly = append(d.MtOnly, p)
		}
	}
	for _, p := range want {
		if !inTable[mtHostKey(p.Name, p.Address)] {
			d.Missing = append(d.Missing, p)
		}
	}
	// конфликт - свой адрес семьи, которого нет среди адресов роутера той
	// же семьи (ipv6-половина своего списка на Keenetic в ndm неприменима:
	// роутер её не хранит - это не конфликт)
	for _, h := range own {
		for _, fam := range []struct{ name, ip string }{{"ipv4", h.IPv4}, {"ipv6", h.IPv6}} {
			if fam.ip == "" {
				continue
			}
			routerAddrs := routerByFamily[h.Name][fam.name]
			if len(routerAddrs) == 0 || containsString(routerAddrs, mtCanonIP(fam.ip)) {
				continue
			}
			d.Conflicts = append(d.Conflicts, MtHostsConflict{
				Name:   h.Name,
				Family: fam.name,
				Own:    mtCanonIP(fam.ip),
				Router: strings.Join(routerAddrs, ", "),
			})
		}
	}
	sort.Slice(d.Conflicts, func(i, j int) bool {
		if d.Conflicts[i].Name != d.Conflicts[j].Name {
			return d.Conflicts[i].Name < d.Conflicts[j].Name
		}
		return d.Conflicts[i].Family < d.Conflicts[j].Family
	})
	return d
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// mtAbsent - соединение с MT не установилось (порт закрыт: не установлен
// или ещё не поднялся), а не ответ демона. mawg без MagiTrickle - легальная
// установка, провалом это не считается. Признак - dial-ошибка net: код
// errno на разных ОС сравнивается по-разному (Windows отдаёт WSA-код).
func mtAbsent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// mtHostsCapable - живая версия MT: rev21+ умеет таблицу. Отказ соединения -
// ошибка (mtAbsent): журнала нет, ближайшие тики пробуют снова - MT может
// появиться (порядок старта служб не гарантирован). MT ответил, но версии
// не отдал (старый бинарь, висящий API) - не умеет, без ошибки: как
// остальные гейты панели, молча.
func (e *Engine) mtHostsCapable(ctx context.Context) (bool, error) {
	if e.mt == nil {
		return false, nil
	}
	v, err := e.mt.GetVersion(ctx)
	if mtAbsent(err) {
		return false, err
	}
	if err != nil {
		return false, nil
	}
	return magitrickle.DnsHostsSupported(v), nil
}

// mtHostsRouter - записи роутера (ip host Keenetic, hosts-файлы OpenWrt).
// Ошибка чтения останавливает пересборку: с неполным снимком PUT вычистил
// бы из таблицы чужие записи (так часть роутера молча терялась из MT,
// когда ndmc не отвечал на «Применить»).
func (e *Engine) mtHostsRouter() ([]dnsmgr.HostEntry, error) {
	runner, ok := e.backend.(platform.ShellRunner)
	if !ok {
		return nil, errors.New("платформа без шелла: записи роутера недоступны")
	}
	if e.backend.Name() == store.PlatformKeenetic {
		cfg, err := dnsmgr.KeeneticRunningConfig(runner.RunShell)
		if err != nil {
			return nil, err
		}
		return dnsmgr.ParseKeeneticHosts(cfg), nil
	}
	return dnsmgr.CollectHostsOpenWrt(runner.RunShell)
}

// MtHostsStatus - таблица MT и сверка с «свои + роутер» (карточка
// «Локальные записи»). Capable=false - MT нет или без rev21 (панель молчит,
// как и раньше); Error - живой MT таблицу не отдал.
func (e *Engine) MtHostsStatus(ctx context.Context, router []dnsmgr.HostEntry) MtHostsStatus {
	capable, err := e.mtHostsCapable(ctx)
	if err != nil || !capable {
		return mtStatus(false)
	}
	have, err := e.mt.DnsHosts(ctx)
	if err != nil {
		st := mtStatus(true)
		st.Error = "таблица MT не читается: " + err.Error()
		return st
	}
	st := mtStatus(true)
	st.Count = len(have.Hosts)
	st.MtHostsDiff = mtHostsDiff(e.store.DnsHosts(), router, have.Hosts)
	st.Synced = st.empty()
	return st
}

// ResyncMtHosts - приводит таблицу MT к «свой список + записи роутера»:
// PUT только при расхождении. reason - кто попросил (строка журнала).
// Ошибка возвращается вызывающему и падает в журнал без шторма
// одинаковых записей (mtHostsFailQuiet). ErrMtHostsUnsupported - MT нет
// или без rev21: не провал, журнал молчит.
func (e *Engine) ResyncMtHosts(ctx context.Context, reason string) (MtHostsStatus, error) {
	e.mtHosts.mu.Lock()
	defer e.mtHosts.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, mtHostsCtx)
	defer cancel()
	capable, err := e.mtHostsCapable(ctx)
	if err != nil {
		// порта нет - тихо: провалом не считаем, нечётные тики пробуют снова
		return mtStatus(false), ErrMtHostsUnsupported
	}
	if !capable {
		e.mtHosts.done = true // до смены бинаря MT делать нечего: вернёмся на пятиминутном тике
		return mtStatus(false), ErrMtHostsUnsupported
	}
	router, err := e.mtHostsRouter()
	if err != nil {
		return e.mtHostsFailView(fmt.Errorf("записи роутера не читаются: %w", err))
	}
	have, err := e.mt.DnsHosts(ctx)
	if err != nil {
		return e.mtHostsFailView(fmt.Errorf("таблица MT не читается: %w", err))
	}
	own := e.store.DnsHosts()
	before := mtHostsDiff(own, router, have.Hosts)
	st := mtStatus(true)
	st.Count = len(have.Hosts)
	st.MtHostsDiff = before
	if before.empty() {
		st.Synced = true
		e.mtHostsGood()
		return st, nil
	}
	want := mtHostsWant(own, router)
	if err := e.mt.SetDnsHosts(ctx, want); err != nil {
		return e.mtHostsFailView(fmt.Errorf("MT не принял таблицу: %w", err))
	}
	e.mtHostsGood()
	e.store.LogEvent("dns", "hosts", fmt.Sprintf("таблица MagiTrickle пересинхронизирована (%s): %s", reason, mtHostsLogDetail(before)))
	// после PUT картина чистая: ответ говорит о результате, а не о том, что было
	done := mtStatus(true)
	done.Count, done.Synced, done.Changed = len(want), true, true
	done.Removed, done.Added = len(before.Stale)+len(before.MtOnly), len(before.Missing)
	return done, nil
}

// mtHostsFailView - статус провала: MT способен, ошибка видна панели.
func (e *Engine) mtHostsFailView(err error) (MtHostsStatus, error) {
	st := mtStatus(true)
	st.Error = err.Error()
	return st, e.mtHostsFail(err)
}

// mtHostsFail - провал: done снимается (ближайший нечётный тик домашки
// повторит - MT мог вернуться после правки записей роутера со старой
// таблицей), в журнал идёт не раньше mtHostsFailQuiet неудач подряд и один
// раз на текст ошибки.
func (e *Engine) mtHostsFail(err error) error {
	e.mtHosts.done = false
	e.mtHosts.fails++
	if e.mtHosts.fails <= mtHostsFailQuiet || e.mtHosts.lastErr == err.Error() {
		return err
	}
	e.mtHosts.lastErr = err.Error()
	e.store.LogEvent("dns", "hosts", "таблица MagiTrickle не синхронизирована: "+err.Error())
	return err
}

// mtHostsGood - синхронизация удалась или не нужна: счётчики в ноль,
// возврат после записанного в журнал провала - событием.
func (e *Engine) mtHostsGood() {
	if e.mtHosts.lastErr != "" {
		e.store.LogEvent("dns", "hosts", "таблица MagiTrickle снова синхронизирована")
	}
	e.mtHosts.done, e.mtHosts.fails, e.mtHosts.lastErr = true, 0, ""
}

// mtHostsLogDetail - журнальная строка правки: счётчики и первые пары
// «имя -> адрес» (имена говорят владельцу больше счётчиков).
func mtHostsLogDetail(d MtHostsDiff) string {
	var b strings.Builder
	list := func(what string, pairs []magitrickle.DnsHostPair) {
		if len(pairs) == 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s %d (", what, len(pairs))
		for i, p := range pairs {
			if i == mtHostsLogNames {
				fmt.Fprintf(&b, "… ещё %d)", len(pairs)-i)
				return
			}
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(p.Name + " -> " + p.Address)
		}
		b.WriteString(")")
	}
	removed := append(append([]magitrickle.DnsHostPair{}, d.Stale...), d.MtOnly...)
	list("убрано", removed)
	list("добавлено", d.Missing)
	return b.String()
}

// mtHostsDue - пора ли фоновая сверка: тот же темп, что пере-резолюция
// каскадов (300с на нечётных тиках), а до первой удачи и после провала -
// каждый нечётный тик.
func (e *Engine) mtHostsDue() bool {
	e.mtHosts.mu.Lock()
	defer e.mtHosts.mu.Unlock()
	return !e.mtHosts.done || houseworkRefreshDNS(e.tickN)
}

// mtHostsSync - фоновая сверка (домашка): ошибка уже в журнале.
func (e *Engine) mtHostsSync(reason string) {
	_, _ = e.ResyncMtHosts(context.Background(), reason)
}

// mtHostsFlag - флаг-файл внешнего скрипта: найден - снят, таблица
// пересобрана. Снимается до синхронизации: при мёртвом MT флаг не должен
// дёргать пересборку каждый тик - досинхронизирует таймер.
func (e *Engine) mtHostsFlag() {
	if _, err := os.Stat(mtHostsFlagPath); err != nil {
		return
	}
	_ = os.Remove(mtHostsFlagPath)
	e.mtHostsSync("флаг-файл " + mtHostsFlagPath)
}
