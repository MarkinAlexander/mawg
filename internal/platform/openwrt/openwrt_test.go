package openwrt

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mawg/internal/platform"
	"mawg/internal/store"
	"mawg/internal/wgconf"
)

// canned: пакетный сбор состояния (PR) - по одному вызову на link/addr
// вместо вызова на каждый интерфейс
func cannedCommand(links, addrs, uci string) func(string, ...string) (string, error) {
	return func(name string, args ...string) (string, error) {
		switch {
		case name == "uci":
			return uci, nil
		case name == "ip" && len(args) > 0 && args[0] == "-4":
			return addrs, nil
		case name == "ip":
			return links, nil
		}
		return "", errors.New("unexpected: " + name)
	}
}

const (
	cannedLinks = "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN\n" +
		"5: proton: <POINTOPOINT,NOARP,UP,LOWER_UP> mtu 1280 qdisc noqueue state UNKNOWN\n" +
		"6: veth0@if7: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc noqueue state UP\n" +
		"7: awgfree: <POINTOPOINT,NOARP> mtu 1280 qdisc noqueue state DOWN\n"
	cannedAddrs = "1: lo    inet 127.0.0.1/8 scope host lo\\       valid_lft forever preferred_lft forever\n" +
		"3: br-lan    inet 192.168.1.1/24 brd 192.168.1.255 scope global br-lan\n" +
		"5: proton    inet 10.2.0.2/32 brd 255.255.255.255 scope global proton\n"
	cannedUCI = "network.loopback=interface\nnetwork.loopback.proto='static'\n" +
		"network.proton=interface\nnetwork.proton.proto='amneziawg'\n" +
		"network.wg0=interface\nnetwork.wg0.proto='wireguard'\n" +
		"network.lan=interface\nnetwork.lan.proto='static'\n"
)

// пакетный снимок: UP/LOWER_UP по флагам, адрес по имени, @-имя без хвоста
func TestInterfaceSnapshot(t *testing.T) {
	got := interfaceSnapshot(cannedCommand(cannedLinks, cannedAddrs, ""))

	p := got["proton"]
	if !p.up || !p.lowerUp || p.address != "10.2.0.2/32" {
		t.Fatalf("proton: %+v", p)
	}
	v := got["veth0"] // @-имя: хвост @if7 срезается
	if !v.up || !v.lowerUp {
		t.Fatalf("veth0: %+v", v)
	}
	a := got["awgfree"] // без UP - оба флага false
	if a.up || a.lowerUp {
		t.Fatalf("awgfree: %+v", a)
	}
	if _, ok := got["lo"]; !ok {
		t.Fatal("lo потерян")
	}
}

// слоты WireGuard/AWG из пакетного снимка: linkUp/address, прочие протоколы
// и loopback - мимо
func TestSlotsImplBatched(t *testing.T) {
	links := "5: wg0: <POINTOPOINT,UP,LOWER_UP> mtu 1420 qdisc noqueue state UNKNOWN\n" +
		"6: awg0: <POINTOPOINT,NOARP> mtu 1280 qdisc noqueue state DOWN\n"
	addrs := "5: wg0    inet 10.6.0.2/32 brd 255.255.255.255 scope global wg0\n"
	slots, err := slotsImpl(cannedCommand(links, addrs, cannedUCI))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]slotsFields{}
	for _, sl := range slots {
		byID[sl.ID] = slotsFields{up: sl.LinkUp, addr: sl.Address}
	}
	if len(slots) != 2 {
		t.Fatalf("слотов %d, хочу 2 (только wireguard/amneziawg): %+v", len(slots), slots)
	}
	wg := byID["wg0"]
	if !wg.up || wg.addr != "10.6.0.2/32" {
		t.Fatalf("wg0: %+v", wg)
	}
	aw := byID["awg0"]
	if aw.up {
		t.Fatalf("awg0: %+v", aw)
	}
	if _, ok := byID["lan"]; ok {
		t.Fatal("static-интерфейс не должен попадать в слоты")
	}
}

type slotsFields struct {
	up   bool
	addr string
}

// после uci commit нужна мягкая перезагрузка network-конфига: ubus reload
// (не рвёт интерфейсы), при его отсутствии - фолбэк init.d reload;
// restart не вызывается ни при каком раскладе
func TestReloadNetwork(t *testing.T) {
	var calls []string
	reloadNetwork(func(name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "ubus" {
			return "", errors.New("ubus недоступен")
		}
		return "", nil
	})
	want := []string{"ubus call network reload", "/etc/init.d/network reload"}
	if len(calls) != 2 || calls[0] != want[0] || calls[1] != want[1] {
		t.Fatalf("цепочка: %v, хочу %v", calls, want)
	}

	calls = nil
	reloadNetwork(func(name string, _ ...string) (string, error) {
		calls = append(calls, name)
		return "", nil
	})
	if len(calls) != 1 || calls[0] != "ubus" {
		t.Fatalf("при живом ubus фолбэка быть не должно: %v", calls)
	}
}

// системные туннели: адреса из пакетного снимка, флаг IFF_UP из flags
func TestSysTunnelsBatchedAddresses(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"tun0", "wg9", "eth0", "ppp0"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		flags := "0x00001091" // IFF_UP
		if name == "eth0" {
			flags = "0x00001090" // down
		}
		if err := os.WriteFile(filepath.Join(dir, name, "flags"), []byte(flags), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	addrs := "9: tun0    inet 10.8.0.1/32 scope global tun0\n" +
		"10: ppp0   inet 10.112.0.2/32 scope global ppp0\n"
	tunnels, err := sysTunnelsImpl(dir, cannedCommand("", addrs, ""))
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]slotsFields{}
	for _, sl := range tunnels {
		byName[sl.Device] = slotsFields{up: sl.LinkUp, addr: sl.Address}
	}
	if len(tunnels) != 3 {
		t.Fatalf("туннелей %d, хочу 3 (eth0 мимо регулярки): %+v", len(tunnels), tunnels)
	}
	tn := byName["tun0"]
	if !tn.up || tn.addr != "10.8.0.1/32" {
		t.Fatalf("tun0: %+v", tn)
	}
	if byName["wg9"].addr != "" {
		t.Fatalf("wg9 без адреса должен остаться пустым: %+v", byName["wg9"])
	}
	pp := byName["ppp0"]
	if !pp.up || pp.addr != "10.112.0.2/32" {
		t.Fatalf("ppp0: %+v", pp)
	}
}

// protoFor: AWG-конфиг (хоть 2.0, хоть 3.x) требует proto amneziawg -
// иначе netifd поднимет чистый WireGuard и хендшейк не состоится
// (кейс amnezia_for_awg); чистый WG в «awg-пуле» безопасен.
func TestProtoForAWGConfig(t *testing.T) {
	str := func(s string) *string { return &s }
	plain := wgconf.Config{Peer: wgconf.Peer{EndpointHost: "203.0.113.41"}}
	awg2 := plain
	awg2.AWG.Jc = str("6")
	awg31 := plain
	awg31.AWG.RandomTrailers = str("on")
	pool := store.Pool{Settings: store.PoolSettings{OpenwrtProto: "wireguard"}}
	if p := protoFor(pool, plain); p != "wireguard" {
		t.Fatalf("чистый WG: %s", p)
	}
	if p := protoFor(pool, awg2); p != "amneziawg" {
		t.Fatalf("AWG 2.0: %s", p)
	}
	if p := protoFor(pool, awg31); p != "amneziawg" {
		t.Fatalf("AWG 3.1-флаг: %s", p)
	}
	awgPool := store.Pool{Settings: store.PoolSettings{OpenwrtProto: "amneziawg"}}
	if p := protoFor(awgPool, plain); p != "amneziawg" {
		t.Fatalf("WG в awg-пуле: %s", p)
	}
}

// сегменты локалки со всех интерфейсов: br-lan и гостевой мост с именами
// uci-секций; WAN-порт без бриджа и /32 (пул) - мимо
func TestLanSubnets(t *testing.T) {
	addrs := "1: lo    inet 127.0.0.1/8 scope host lo\n" +
		"3: br-lan    inet 192.168.1.1/24 brd 192.168.1.255 scope global br-lan\n" +
		"4: br-guest  inet 10.1.30.1/24 brd 10.1.30.255 scope global br-guest\n" +
		"6: eth1      inet 192.168.8.2/24 brd 192.168.8.255 scope global eth1\n" +
		"5: proton    inet 10.2.0.2/32 brd 255.255.255.255 scope global proton\n"
	uci := "network.lan=interface\nnetwork.lan.device='br-lan'\nnetwork.lan.proto='static'\n" +
		"network.guest=interface\nnetwork.guest.device='br-guest'\nnetwork.guest.proto='static'\n" +
		"network.wan=interface\nnetwork.wan.device='eth1'\nnetwork.wan.proto='dhcp'\n"
	out, err := lanSubnets(cannedCommand("", addrs, uci))
	if err != nil {
		t.Fatalf("lanSubnets: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("сегменты: %+v", out)
	}
	if out[0].CIDR != "10.1.30.0/24" || out[0].Iface != "br-guest" || out[0].Title != "guest" {
		t.Fatalf("гостевой: %+v", out[0])
	}
	if out[1].CIDR != "192.168.1.0/24" || out[1].Iface != "br-lan" || out[1].Title != "lan" {
		t.Fatalf("домашний: %+v", out[1])
	}

	// мостов нет вовсе (нестандартная разбивка) - отдаём всё с адресами
	out, err = lanSubnets(cannedCommand("", "4: eth0    inet 192.168.1.1/24 brd 192.168.1.255 scope global eth0\n", ""))
	if err != nil || len(out) != 1 || out[0].Iface != "eth0" {
		t.Fatalf("фолбэк без мостов: %v %+v", err, out)
	}
}

// route6-пин v6-цели пробы (живой кейс owrt 16.12.2026: без пина
// ping -6 падал «Network unreachable» при живом туннеле WARP)
func TestProbeRouteV6(t *testing.T) {
	v6cfg := wgconf.Config{Addresses: []string{"172.16.0.2/32", "2606:4700:110::1/128"}}
	v4cfg := wgconf.Config{Addresses: []string{"172.16.0.2/32"}}

	// конфиг с v6 и незаданной целью - авто-цель
	got := probeRouteV6(store.Pool{}, v6cfg, "warp")
	if len(got) != 3 || !strings.Contains(got[2], platform.DefaultProbeV6Target) || !strings.Contains(got[1], "'warp'") {
		t.Fatalf("auto target pin: %v", got)
	}
	// заданный literal v6 приоритетнее авто
	p := store.Pool{Settings: store.PoolSettings{ProbeV6: &store.ProbeConfig{Type: "icmp", Target: "2001:4860:4860::8888"}}}
	got = probeRouteV6(p, v6cfg, "warp")
	if len(got) != 3 || !strings.Contains(got[2], "2001:4860:4860::8888") {
		t.Fatalf("explicit target pin: %v", got)
	}
	// http-цель не пинится (AAAA динамический)
	p.Settings.ProbeV6.Target = "http://www.google.com/"
	if got = probeRouteV6(p, v6cfg, "warp"); got != nil {
		t.Fatalf("http target must not pin: %v", got)
	}
	// туннель без v6 - пина нет
	if got = probeRouteV6(store.Pool{}, v4cfg, "warp"); got != nil {
		t.Fatalf("v4-only config must not pin: %v", got)
	}
}
