package web

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"

	"mawg/internal/magitrickle"
	"mawg/internal/store"
)

// Группа «устройство целиком через пул» (слово владельца 2026-10-28):
// один-несколько IP локальной сети, ВЕСЬ их трафик уходит в пул.
//
// Механика без правок форка (43-док): у группы sources=[IP] (src-гвард
// отсекает чужие хосты) + статическое правило subnet 0.0.0.0/0 (любое
// назначение). Доступ к самому роутеру не теряется архитектурно: адреса
// роутера живут в local-таблице маршрутизации (приоритет 0), её смотрят
// РАНЬШЕ fwmark-правила MT - помеченный пакет до роутера всё равно
// доставляется в INPUT.
//
// Приоритет: цепочки групп вшиты в PREROUTING по порядку списка, а MARK
// не терминирует - при совпадении назначений метку перезаписывает
// ПОСЛЕДНЯЯ сработавшая цепочка. Поэтому группа устройства ставится в
// КОНЕЦ списка: её метка побеждает над любыми группами назначений
// (домены/гео) и устройство целиком уходит в свой пул.

// deviceGroupColor - фирменный цвет чипа умного каскада (слово владельца
// 2026-10-25): группа устройства визуально того же семейства.
const deviceGroupColor = "#27d1ce"

const deviceGroupRule = "0.0.0.0/0"

func deviceGroupName(first string, n int) string {
	if n > 1 {
		return fmt.Sprintf("Устройство: %s +%d", first, n-1)
	}
	return "Устройство: " + first
}

func buildDeviceGroup(pool store.Pool, name string, sources []string) magitrickle.Group {
	return buildDeviceGroupOn(pool.DeviceName(), name, sources)
}

// buildDeviceGroupOn - группа «устройство целиком» на любом интерфейсе:
// пуле или внешнем (слово владельца 11.2026: для внешнего - сразу
// указать, какие устройства пускать, чтобы правило сделалось)
func buildDeviceGroupOn(device, name string, sources []string) magitrickle.Group {
	return magitrickle.Group{
		Name:      name,
		Interface: device,
		Color:     deviceGroupColor,
		Enable:    true,
		Sources:   sources,
		Rules: []magitrickle.Rule{
			{Type: "subnet", Rule: deviceGroupRule, Enable: true},
		},
	}
}

// routerAddrHit - каким адресом роутера источник пересекается: exact=true
// для точного IP, иначе подсеть накрыла адрес ra. Адрес роутера в группе
// ЗАПРЕЩЁН: исходящие пакеты туннеля (инкапсуляция WireGuard, запросы
// DNS-каскада) имеют src роутера, пройдут src-гвард и получат метку -
// маршрут по метке ушлёт их обратно в туннель. Петля (живой кейс 0.62:
// 6 млн пакетов за минуты) выжгает CPU и рвёт весь egress роутера.
// Адреса роутера сравниваются как отдельные ХОСТЫ: маска интерфейса
// описывает линк, а не «адреса роутера» (кейс 0.62: br0 /24 ложно накрыл
// всю локалку). Подсеть, накрывшая адрес, - не всегда отказ: гостевой
// сегмент (шлюз сегмента - сам роутер) легален на форке rev23+, где
// syncLocalOnly держит OUTPUT-прыжок снятым.
func routerAddrHit(src string, routerAddrs []net.IP) (hit net.IP, exact bool) {
	if ip := net.ParseIP(src); ip != nil {
		for _, ra := range routerAddrs {
			if ra.Equal(ip) {
				return ra, true
			}
		}
		return nil, false
	}
	_, ipnet, err := net.ParseCIDR(src)
	if err != nil {
		return nil, false
	}
	for _, ra := range routerAddrs {
		if ipnet.Contains(ra) {
			return ra, false
		}
	}
	return nil, false
}

// routerAddrConflicts - пересекается ли источник с адресами роутера хоть
// как-то (для мест, где подсеть-покрытие разрешать нечем).
func routerAddrConflicts(src string, routerAddrs []net.IP) bool {
	ra, _ := routerAddrHit(src, routerAddrs)
	return ra != nil
}

// routerIPv4s - адреса (IPv4+loopback) всех интерфейсов роутера, хостами.
// var для тестов: на тестовой машине адреса - её собственная LAN.
var routerIPv4s = func() []net.IP {
	var out []net.IP
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := ipnet.IP.To4(); v4 != nil {
				out = append(out, v4)
			}
		}
	}
	return out
}

// mtCreateDeviceGroup - POST /api/v1/mt/device-group {pool, name?, ips[],
// confirm?}: создать группу устройства и поставить её последней
// (сильнейшая позиция). Коллизии адресов (другой пул / глобальные
// исключения) - 409 со списком и подтверждением, не запрет (слово
// владельца 30.10, паттерн петлезащиты DnsView).
func (s *Server) mtCreateDeviceGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pool    string   `json:"pool"`
		Iface   string   `json:"iface"`
		Name    string   `json:"name"`
		IPs     []string `json:"ips"`
		Confirm bool     `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.Pool == "" && req.Iface == "") {
		writeErr(w, fmt.Errorf("нужен pool или iface и хотя бы один IP устройства"))
		return
	}
	// цель - внешний интерфейс (слово владельца 11.2026): группа MT без
	// реестра привязок (реестр - про пулы: переезды и удаление пула)
	device := req.Iface
	target := req.Iface
	var pool store.Pool
	if req.Pool != "" {
		if req.Iface != "" {
			writeErr(w, fmt.Errorf("цель одна: pool или iface"))
			return
		}
		p, ok := s.store.Pool(req.Pool)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if p.Disabled {
			writeErr(w, fmt.Errorf("пул %s выключен - включите его, иначе устройство останется без интернета (blackhole)", p.Name))
			return
		}
		pool, device, target = p, p.DeviceName(), p.Name
	} else if s.store.IfaceModes()[req.Iface] != store.IfaceExternal {
		writeErr(w, fmt.Errorf("%s ещё не внешний интерфейс: сначала «Сделать внешним» на вкладке «Интерфейсы»", req.Iface))
		return
	}
	sources, err := normalizeSources(req.IPs)
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(sources) == 0 {
		writeErr(w, fmt.Errorf("нужен хотя бы один IP устройства (например 192.168.1.50; можно подсеть 192.168.1.0/24)"))
		return
	}
	// адрес роутера нельзя: петля туннеля (см. routerAddrHit). Подсеть,
	// накрывшая адрес (гостевой сегмент целиком в пул), допустима на
	// rev23+: группе выставляем LocalOnly, и её OUTPUT-прыжок не
	// возвращается (пул - дефолтным синком localOnly, внешний интерфейс -
	// никто флаг не перетирает); на старых ревизиях отказ.
	routerAddrs := routerIPv4s()
	coversRouter := false
	for _, src := range sources {
		ra, exact := routerAddrHit(src, routerAddrs)
		switch {
		case exact:
			writeErr(w, fmt.Errorf("%s - это адрес самого роутера: его трафик в пул заводить нельзя (инкапсуляция туннеля замкнётся на себя). Укажите адрес устройства локальной сети - телефон, ноутбук", src))
			return
		case ra == nil:
			continue
		case !s.mtLocalOnlyCapable(r.Context()):
			writeErr(w, fmt.Errorf("%s - подсеть накрывает адрес роутера (%s): подключённый MagiTrickle без localOnly (нужен форк 0.8.2-rev23+) завернёт трафик роутера в пул и зациклит инкапсуляцию. Обновите форк или перечислите адреса устройств по одному", src, ra))
			return
		}
		coversRouter = true
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = deviceGroupName(sources[0], len(sources))
	}
	// коллизии адресов между пулами и с глобальными исключениями
	// (97-док): 409 + подтверждение, предупреждаем именами пулов
	conflicts := findBindingConflicts(s.store.DeviceBindings(), s.store.Excludes(), target, sources)
	if len(conflicts) > 0 && !req.Confirm {
		bindingConflicts409(w, conflicts)
		return
	}
	if len(conflicts) > 0 {
		s.store.LogEvent("rules", "device-bindings", fmt.Sprintf(
			"коллизия адресов подтверждена вручную: %s -> %s", strings.Join(sources, ", "), target))
	}
	client := s.mtClient()
	if err := client.EnsureHealthy(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	// дубль имени не создаём (панель показывает группы по имени)
	groups, err := client.GroupsWithRules(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, g := range groups {
		if g.Name == name {
			writeErr(w, fmt.Errorf("группа %q уже есть - дайте другое имя", name))
			return
		}
	}
	g := buildDeviceGroupOn(device, name, sources)
	// подсеть с адресом роутера в источниках: без localOnly OUTPUT-прыжок
	// форка завернул бы трафик роутера в эту группу (см. развилку выше)
	if coversRouter {
		g.LocalOnly = true
	}
	// AddGroup = append в конец списка одним bulk PUT в защитном окне
	if err := s.engine.RetryMTWrite("panel", func() error {
		return client.AddGroup(r.Context(), g)
	}); err != nil {
		writeErr(w, err)
		return
	}
	client.RefreshShadow(r.Context())
	if req.Pool != "" {
		// зеркало связки в реестре (97-док): карточка пула и коллизии
		s.deviceBindingUpsert(pool.Name, name, sources)
	}
	s.store.LogEvent("rules", "magitrickle", fmt.Sprintf(
		"группа устройства %q: весь трафик %d адрес(ов) через %s (%s)", name, len(sources), target, g.Interface))
	// созданную группу (с id от MT) возвращаем перечитыванием
	if groups, err = client.GroupsWithRules(r.Context()); err == nil {
		for _, ng := range groups {
			if ng.Name == name {
				writeJSON(w, http.StatusOK, ng)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "created"})
}

// deviceGroupOf - выглядит ли группа как «устройство целиком» (для бейджа
// в списке групп: sources непусты и есть статика 0.0.0.0/0).
func deviceGroupOf(g magitrickle.Group) bool {
	if len(g.Sources) == 0 {
		return false
	}
	for _, r := range g.Rules {
		if r.Type == "subnet" && r.Rule == deviceGroupRule && r.Enable {
			return true
		}
	}
	return false
}

// ipHint - краткая подсказка валидации адреса для UI-диалога.
func ipHint(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if ip := net.ParseIP(s); ip != nil {
		return ""
	}
	if _, _, err := net.ParseCIDR(s); err == nil {
		return ""
	}
	return "не IP и не подсеть"
}
