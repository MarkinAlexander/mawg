package rotator

import (
	"embed"
	"net"
	"net/netip"
	"strings"
)

// Адреса DC Telegram - запечённая таблица tgdata/telegram-dc.tsv (DC, роль,
// IPv4, v6-цель): ей пользуется чекер, ручная матрица и шаблон правил
// привязки «IPv4 -> v6-цель».
//
//go:embed tgdata/telegram-dc.tsv
var tgDataFS embed.FS

// TelegramRanges - адресное пространство DC Telegram (v4 и v6): subnet-правило
// группы считается телеграмным, если лежит внутри него.
var TelegramRanges = []netip.Prefix{
	netip.MustParsePrefix("149.154.160.0/20"),
	netip.MustParsePrefix("91.108.4.0/22"),
	netip.MustParsePrefix("91.108.56.0/23"), // DC5
	netip.MustParsePrefix("2001:b28:f23d::/48"),
	netip.MustParsePrefix("2001:67c:4e8::/47"),
	netip.MustParsePrefix("2001:b28:f23f::/48"),
}

// TGDC - дата-центр: адреса, которыми клиенты приходят к нему.
type TGDC struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
}

type tgDCTable struct {
	dcs  []TGDC
	unit map[string]string // IPv4 -> «DC/роль»
	v6   map[string]string // IPv4 -> v6-цель таблицы (шаблон правила привязки)
}

var tgTable = loadTGTable()

func loadTGTable() tgDCTable {
	t := tgDCTable{unit: map[string]string{}, v6: map[string]string{}}
	raw, err := tgDataFS.ReadFile("tgdata/telegram-dc.tsv")
	if err != nil {
		return t
	}
	names := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || strings.HasPrefix(f[0], "#") {
			continue
		}
		dc, role, addr := f[0], f[1], f[2]
		if ip, err := netip.ParseAddr(addr); err != nil || !ip.Is4() {
			continue
		}
		if !names[dc] {
			names[dc] = true
			t.dcs = append(t.dcs, TGDC{Name: dc})
		}
		for i := range t.dcs {
			if t.dcs[i].Name == dc {
				t.dcs[i].Addresses = append(t.dcs[i].Addresses, addr)
			}
		}
		t.unit[addr] = dc + "/" + role
		if len(f) >= 4 {
			t.v6[addr] = f[3]
		}
	}
	return t
}

// TelegramDCs - дата-центры с адресами.
func TelegramDCs() []TGDC { return tgTable.dcs }

// tgDCUnit - «DC/роль» адреса: группа живости. Мёртвый адрес при живом
// соседе из того же DC - не смерть DC (инцидент 18.12.2026).
func tgDCUnit(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	return tgTable.unit[addr]
}

// TGDCV6Target - v6-цель адреса из таблицы (шаблон правила привязки).
func TGDCV6Target(addr string) string { return tgTable.v6[addr] }

// Endpoints - адреса с портом 443.
func (d TGDC) Endpoints() []string {
	out := make([]string, 0, len(d.Addresses))
	for _, a := range d.Addresses {
		out = append(out, net.JoinHostPort(a, "443"))
	}
	return out
}
