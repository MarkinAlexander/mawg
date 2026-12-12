package relay

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"mawg/internal/platform"
	"mawg/internal/store"
)

// housekeepingInterval - периодический Sync: восстановление правил
// после пересборки Netfilter на роутере (NDM/firewall) и устаревших
// маршрутов. Дёшево: diff по факту, без изменений - ни одной команды.
var housekeepingInterval = 60 * time.Second

// v6ProbeTarget - цель проверки IPv6-доступности через пул: Cloudflare
// DNS по TCP (общая точка, не Telegram-специфичная). Успешное TCP-
// соединение = IPv6 внутри туннеля работает; handshake WG и IPv4-пробы
// этого не доказывают (требование ТЗ: различать состояние туннеля и
// доступность IPv6 внутри него).
var v6ProbeTarget = netip.MustParseAddrPort("[2606:4700:4700::1111]:53")

// v6ProbeTTL - кэш результата проверки.
var v6ProbeTTL = 2 * time.Minute

// V6Status - результат проверки IPv6-доступности пула.
type V6Status struct {
	OK     bool      `json:"ok"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
}

// Snapshot - состояние IP Override для панели.
type Snapshot struct {
	Running  bool       `json:"running"`
	Port     int        `json:"port"`
	Active   int64      `json:"active"`
	OK       int64      `json:"ok"`
	Failed   int64      `json:"failed"`
	Pools    []string   `json:"pools"`
	LastErr  string     `json:"lastError,omitempty"`
}

// Manager - жизненный цикл IP Override: store -> resolver -> server ->
// netfilter-перехват -> per-target маршруты. Применение - в один поток
// (explicit Sync из веб-слоя + housekeeping-тикере): параллельных
// мутаций правил нет.
//
// Порядок включения: резолвер -> listener -> маршруты -> перехват
// (сначала готовый relay, потом правила). Отключения - обратный:
// сначала снятие перехвата, потом relay.
type Manager struct {
	store       *store.Store
	backend     platform.Backend
	log         func(format string, args ...any)
	resolver    *StaticResolver
	routes      *RouteSync
	interceptor Interceptor

	// инъекции раннеров для тестов (nil - платформенный exec)
	iptRun  func(args ...string) (string, error)
	nftRun  func(args []string, stdin string) (string, error)
	runCmd  func(name string, args ...string) (string, error)

	mu      sync.Mutex
	server  *Server
	port    int
	running bool
	lastErr string
	pools   []string

	v6mu sync.Mutex
	v6   map[string]V6Status
}

func NewManager(st *store.Store, be platform.Backend, log func(format string, args ...any)) *Manager {
	if log == nil {
		log = func(string, ...any) {}
	}
	m := &Manager{
		store:    st,
		backend:  be,
		log:      log,
		resolver: NewStaticResolver(nil),
		v6:       map[string]V6Status{},
	}
	subnets := func() ([]platform.LocalSubnet, error) {
		if sl, ok := be.(platform.SubnetLister); ok {
			return sl.LocalSubnets()
		}
		return nil, errors.New("платформа не перечисляет локальные подсети")
	}
	switch be.Name() {
	case store.PlatformKeenetic:
		m.interceptor = NewKeeneticInterceptor(m.keeneticRun, subnets)
	case store.PlatformOpenwrt:
		m.interceptor = NewOpenwrtInterceptor(m.openwrtExec, subnets)
	}
	m.routes = NewRouteSync(func(name string, args ...string) (string, error) {
		if m.runCmd != nil {
			return m.runCmd(name, args...)
		}
		return m.execRun(name, args...)
	})
	return m
}

// Start - первичный Sync (восстановление после перезагрузки) и
// housekeeping-цикл до отмены ctx (остановка менеджера).
func (m *Manager) Start(ctx context.Context) {
	if m.interceptor == nil {
		return // платформа без перехвата (тест/дев): менеджер спит
	}
	if err := m.Sync(); err != nil {
		m.log("IP Override: %v", err)
	}
	go func() {
		t := time.NewTicker(housekeepingInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				m.Stop()
				return
			case <-t.C:
				if err := m.Sync(); err != nil {
					m.log("IP Override: %v", err)
				}
			}
		}
	}()
}

// Sync - пересчитать желаемое состояние из store и применить.
// Вызывается веб-слоем после любого изменения правил и тикером.
func (m *Manager) Sync() error {
	var (
		compiledAll []compiledRule
		poolRules   []PoolRules
		routeWant   = map[string]string{}
		pools       []string
	)
	for _, p := range m.store.Pools() {
		ov := p.Settings.Override
		if p.Disabled || ov == nil || !ov.Enabled || p.Settings.EngineMode == "singbox" {
			continue // движковый пул: системного интерфейса WG/AWG нет
		}
		compiled, err := CompileRules(p.Name, ov.Rules)
		if err != nil {
			return m.fail(fmt.Errorf("пул %s: %w", p.Name, err))
		}
		compiledAll = append(compiledAll, compiled...)
		var srcs []string
		for _, r := range ov.Rules {
			if r.RuleOn() {
				srcs = append(srcs, r.Sources...)
			}
		}
		poolRules = append(poolRules, PoolRules{PoolID: p.Name, Enabled: true, Sources: srcs})
		if len(compiled) > 0 {
			dev := p.DeviceName()
			for _, c := range compiled {
				routeWant[hostPrefix(c.target)] = dev
			}
		}
		pools = append(pools, p.Name)
	}
	if err := checkConflicts(compiledAll); err != nil {
		return m.fail(err)
	}
	specs, err := CompileIntercept(poolRules, m.relayPort())
	if err != nil {
		return m.fail(err)
	}

	if len(compiledAll) == 0 {
		// отключение: сначала снятие перехвата новых соединений,
		// потом маршруты, потом listener
		if err := m.interceptor.Apply(nil); err != nil {
			return m.fail(err)
		}
		if err := m.routes.Clear(); err != nil {
			return m.fail(err)
		}
		m.stopServer()
		m.resolver.SetRules(nil)
		m.setSnapshot(false, 0, pools, "")
		return nil
	}
	m.resolver.SetRules(compiledAll)
	if err := m.ensureServer(); err != nil {
		return m.fail(err)
	}
	if err := m.routes.Apply(routeWant); err != nil {
		m.log("IP Override: маршруты: %v", err) // правила важнее маршрутов
	}
	if err := m.interceptor.Apply(specs); err != nil {
		return m.fail(err)
	}
	m.setSnapshot(true, m.relayPort(), pools, "")
	return nil
}

// Stop - снять перехват, маршруты и listener (shutdown демона).
func (m *Manager) Stop() {
	if m.interceptor != nil {
		_ = m.interceptor.Apply(nil)
	}
	_ = m.routes.Clear()
	m.stopServer()
}

// Snapshot - состояние для панели.
func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Snapshot{Running: m.running, Port: m.port, Pools: m.pools, LastErr: m.lastErr}
	if m.server != nil {
		s.Active = m.server.Stats.Active.Load()
		s.OK = m.server.Stats.OK.Load()
		s.Failed = m.server.Stats.Failed.Load()
	}
	return s
}

// ProbeV6 - проверка IPv6-доступности через интерфейс пула (кэш TTL).
func (m *Manager) ProbeV6(poolID string) V6Status {
	m.v6mu.Lock()
	defer m.v6mu.Unlock()
	if st, ok := m.v6[poolID]; ok && time.Since(st.At) < v6ProbeTTL {
		return st
	}
	st := m.probeV6Now(poolID)
	m.v6[poolID] = st
	return st
}

// ProbeV6Fresh - принудительная проверка IPv6-доступности (минуя кэш).
func (m *Manager) ProbeV6Fresh(poolID string) V6Status {
	m.v6mu.Lock()
	defer m.v6mu.Unlock()
	st := m.probeV6Now(poolID)
	m.v6[poolID] = st
	return st
}

func (m *Manager) probeV6Now(poolID string) V6Status {
	dev, ok := m.deviceFor(poolID)
	if !ok {
		return V6Status{Detail: "пул недоступен (нет активного конфига или интерфейс не поднят)", At: time.Now()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	conn, err := dialViaDevice(ctx, dev, v6ProbeTarget)
	if err != nil {
		return V6Status{Detail: fmt.Sprintf("IPv6 через %s: %v", dev, err), At: time.Now()}
	}
	_ = conn.Close()
	return V6Status{OK: true, At: time.Now()}
}

// deviceFor - системный интерфейс пула для relay (цель
// SO_BINDTODEVICE). fail closed: выключенный пул, движковый пул,
// отсутствие активного конфига - звонка нет (неявного выхода в WAN нет).
func (m *Manager) deviceFor(poolID string) (string, bool) {
	p, ok := m.store.Pool(poolID)
	if !ok || p.Disabled || p.Settings.EngineMode == "singbox" {
		return "", false
	}
	if m.store.State(poolID).ActiveFile == "" {
		return "", false
	}
	dev := p.DeviceName()
	if dev == "" {
		return "", false
	}
	return dev, true
}

func (m *Manager) relayPort() int {
	if p := m.store.Settings().RelayPort; p > 0 && p < 65536 {
		return p
	}
	return DefaultPort
}

func (m *Manager) ensureServer() error {
	port := m.relayPort()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running && m.port == port {
		return nil
	}
	if m.running {
		m.server.Stop()
		m.running = false
	}
	srv := NewServer(m.resolver, m.deviceFor, port, m.log)
	if err := srv.Start(); err != nil {
		return fmt.Errorf("listener relay на порту %d: %w", port, err)
	}
	m.server = srv
	m.port = port
	m.running = true
	return nil
}

func (m *Manager) stopServer() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running && m.server != nil {
		m.server.Stop()
	}
	m.running = false
}

func (m *Manager) fail(err error) error {
	m.setSnapshot(m.running, m.port, m.pools, err.Error())
	return err
}

func (m *Manager) setSnapshot(running bool, port int, pools []string, lastErr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running, m.port, m.pools, m.lastErr = running, port, pools, lastErr
}

// CheckOverrideConflicts - проверка пересекающихся источников всех пулов
// (web-слой вызывает до сохранения: конфликтная конфигурация не
// попадает в store). Ошибка - с парами пулов и источников.
func CheckOverrideConflicts(pools map[string][]store.OverrideRule) error {
	var all []compiledRule
	names := make([]string, 0, len(pools))
	for name := range pools {
		names = append(names, name)
	}
	sort.Strings(names) // детерминированный порядок сообщений
	for _, name := range names {
		c, err := CompileRules(name, pools[name])
		if err != nil {
			return fmt.Errorf("пул %s: %w", name, err)
		}
		all = append(all, c...)
	}
	return checkConflicts(all)
}

// checkConflicts - пересекающиеся источники разных пулов отклоняются
// с понятным сообщением (ТЗ: однозначное разрешение конфликта для
// первой версии - отказ конфигурации).
func checkConflicts(rules []compiledRule) error {
	for i := range rules {
		for j := i + 1; j < len(rules); j++ {
			if rules[i].poolID == rules[j].poolID {
				continue
			}
			for _, a := range rules[i].sources {
				for _, b := range rules[j].sources {
					if prefixesIntersect(a, b) {
						return fmt.Errorf("конфликт IP Override: пулы %q и %q пересекаются в источниках %s и %s - оставьте адрес в одном пуле",
							rules[i].poolID, rules[j].poolID, a, b)
					}
				}
			}
		}
	}
	return nil
}

// prefixesIntersect - пересечение двух IPv4-префиксов: более короткий
// содержит базовый адрес более длинного (равные длины - равенство).
func prefixesIntersect(a, b netip.Prefix) bool {
	if a.Bits() <= b.Bits() {
		return a.Contains(b.Addr())
	}
	return b.Contains(a.Addr())
}

// hostPrefix - /32 (IPv4) или /128 (IPv6) из адреса цели.
func hostPrefix(addr netip.Addr) string {
	if addr.Is4() {
		return addr.String() + "/32"
	}
	return addr.String() + "/128"
}

// ---- раннеры команд (инъекируемые; по умолчанию - exec) ----

func (m *Manager) execRun(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(cmd.Environ(), "PATH=/opt/sbin:/sbin:/usr/sbin:/usr/bin:/bin")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (m *Manager) keeneticRun(args ...string) (string, error) {
	if m.iptRun != nil {
		return m.iptRun(args...)
	}
	return m.execRun("iptables", args...)
}

func (m *Manager) openwrtExec(args []string, stdin string) (string, error) {
	if m.nftRun != nil {
		return m.nftRun(args, stdin)
	}
	return execRunNft(args, stdin)
}

func execRunNft(args []string, stdin string) (string, error) {
	cmd := exec.Command("nft", args...)
	cmd.Env = append(cmd.Environ(), "PATH=/opt/sbin:/sbin:/usr/sbin:/usr/bin:/bin")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}