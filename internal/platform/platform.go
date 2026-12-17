package platform

import (
	"net"
	"net/netip"
	"strings"
	"time"

	"mawg/internal/store"
	"mawg/internal/wgconf"
)

// PingArgs keeps interface probes on the requested address family.
func PingArgs(device, target string) []string {
	args := []string{"-I", device, "-c", "1", "-W", "2", target}
	if ip := net.ParseIP(target); ip != nil && ip.To4() == nil {
		args = append([]string{"-6"}, args...)
	}
	return args
}

// DefaultProbeV6Target - авто-цель проверки IPv6 (слово владельца
// 16.12.2026): anycast-DNS Cloudflare отвечает ICMP по v6 из любой
// сети. Используется авто-пробой ротатора и пином route6 на openwrt.
const DefaultProbeV6Target = "2606:4700:4700::1111"

// ProbeV6PinTarget - цель пина v6-пробы в kernel (пин ставят бэкенды
// после поднятия интерфейса): заданный literal IPv6 или авто-цель для
// конфигов с v6-адресом; "" - пин не нужен (http-цель с динамическим
// AAAA или туннель без v6 - осознанное ограничение).
func ProbeV6PinTarget(pool store.Pool, cfg wgconf.Config) string {
	hasV6 := false
	for _, a := range cfg.Addresses {
		if strings.Contains(a, ":") {
			hasV6 = true
			break
		}
	}
	if !hasV6 {
		return ""
	}
	if p := pool.Settings.ProbeV6; p != nil {
		ip := net.ParseIP(p.Target)
		if ip == nil || ip.To4() != nil {
			return ""
		}
		return p.Target
	}
	return DefaultProbeV6Target
}

func ParseIPv6Routes(output string) map[string][]netip.Prefix {
	routes := map[string][]netip.Prefix{}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "unreachable", "prohibit", "blackhole", "throw", "local", "broadcast", "multicast":
			continue
		}
		raw := fields[0]
		if raw == "default" {
			raw = "::/0"
		}
		prefix, err := netip.ParsePrefix(raw)
		if err != nil || !prefix.Addr().Is6() {
			continue
		}
		for i := 1; i+1 < len(fields); i++ {
			if fields[i] == "dev" {
				routes[fields[i+1]] = append(routes[fields[i+1]], prefix.Masked())
				break
			}
		}
	}
	return routes
}

func HasIPv6Route(routes map[string][]netip.Prefix, device string) bool {
	for _, prefix := range routes[device] {
		if prefix.Bits() == 0 || prefix.Addr().IsGlobalUnicast() {
			return true
		}
	}
	return false
}

func HasIPv6RouteTo(routes map[string][]netip.Prefix, device, target string) bool {
	addr, err := netip.ParseAddr(target)
	if err != nil || !addr.Is6() {
		return false
	}
	for _, prefix := range routes[device] {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

type TunnelStatus struct {
	LinkUp       bool
	Connected    bool
	HandshakeAgo int
}

type SlotInfo struct {
	ID          string `json:"id"`
	Device      string `json:"device"`
	Description string `json:"description"`
	LinkUp      bool   `json:"linkUp"`
	Connected   bool   `json:"connected"`
	Managed     bool   `json:"managed"`
	Address     string `json:"address,omitempty"`
}

type Backend interface {
	Name() string
	Detect() error
	Slots() ([]SlotInfo, error)
	SysTunnels() ([]SlotInfo, error)
	Apply(pool store.Pool, cfg wgconf.Config) error
	Up(pool store.Pool) error
	Down(pool store.Pool) error
	// Destroy вычищает интерфейс роутера при удалении пула: Down гасит
	// линк/адрес, но сам слот/uci-секция остаются призраками в вебе роутера
	Destroy(pool store.Pool) error
	Status(pool store.Pool) (TunnelStatus, error)
	Probe(pool store.Pool, host string) (ok bool, rttMs int, err error)
	IfaceHandshake(device string) int
	ProbeDevice(device, target string) (ok bool, rttMs int)
	RestartMagitrickle() error
	// MTConfigPath - дисковый конфиг MagiTrickle на этой платформе
	// (цел при усечённом рантайме, спасает группы рестартом демона);
	// пусто = платформа не знает пути, бэкапится только shadow.
	MTConfigPath() string
	SaveConfig() error
}

// Endpointer - опциональная возможность платформы: адреса (без портов)
// удалённых пиров роутерного WG-интерфейса. Нужно каскадам с
// iface-источником (баг владельца: панель требовала адреса от руки,
// хотя Кинетик отдаёт их в RCI/ndmc).
type Endpointer interface {
	IfaceEndpoints(device string) ([]string, error)
}

type IPv6RouteReader interface {
	IPv6Routes() (map[string][]netip.Prefix, error)
}

// LocalSubnet - IPv4-подсеть интерфейса самого роутера: домашняя LAN,
// гостевой сегмент и т.д. CIDR - сетевой адрес («192.168.1.0/24»);
// Title - человеческое имя сегмента, если платформа его знает
// (описание интерфейса в RCI), иначе пусто.
type LocalSubnet struct {
	CIDR  string `json:"cidr"`
	Iface string `json:"iface"`
	Title string `json:"title,omitempty"`
}

// SubnetLister - опциональная возможность платформы: все локальные
// IPv4-подсети роутера. Нужно панели для галочек «локальные сети» в
// источниках группы (гостевые сегменты Кинетика не добавить по одному
// хосту); веб-слой при ошибке/отсутствии падает на ядерный перебор.
type SubnetLister interface {
	LocalSubnets() ([]LocalSubnet, error)
}

// ShellRunner - опциональная возможность платформы: ограниченный шелл.
// Нужен DNS-менеджеру: состояние dnsmasq/remap53 и uci-мутации
// (46-док §3, срез OpenWrt 64-док).
type ShellRunner interface {
	RunShell(script string, timeout time.Duration) (string, error)
}

// SlotCreator - опциональная возможность платформы: создание нового
// WG-слота (Keenetic). Генератору WARP нужно оно при первом warp-пуле
// на роутере, где слотов ещё нет (85-док: авто-слот в мастере).
type SlotCreator interface {
	CreateSlot() (string, error)
}
