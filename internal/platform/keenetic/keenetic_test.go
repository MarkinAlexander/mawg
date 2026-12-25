package keenetic

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mawg/internal/store"
	"mawg/internal/wgconf"
)

const versionOut = `
          release: 5.01.C.3.0-1
          sandbox: stable
            title: 5.1.3
             arch: mips
           components: acl,base,cloudcontrol,corewireless,dhcpd,
                       dns-filter,dot1x,easyeasy,
                       ntfs,ntfs-utils,openvpn,opkg,opkg-kmod-fs,
                       pingcheck,pptp,vpnserver-l2tp,webdav,wireguard,
                       wireguard-server,zerotier
           manufacturer: Keenetic Ltd.
              model: Giga (KN-1011)
`

// detект: NDM CLI не ответил (инцидент пользователя 15.11: ndmc
// system failed [0xcffd0062] валил запуск mawg целиком) - вердикт
// ErrNDMDown (панель стартует в деградировавшем режиме); ndmc жив -
// семантические проверки как раньше и НЕ как ErrNDMDown
// detект: NDM CLI не ответил (инцидент пользователя 15.11: ndmc
// system failed [0xcffd0062] валил запуск mawg целиком) - вердикт
// ErrNDMDown (панель стартует в деградировавшем режиме); ndmc жив -
// семантические проверки как раньше и НЕ как ErrNDMDown
func TestDetectVerdict(t *testing.T) {
	down := "ndmc \"show version\": exit status 1: [C] Nov 15 01:45:29 ndm: ndmc: system failed [0xcffd0062].\n[C] Nov 15 01:45:29 ndm: Cli::Main: failed to initialize."
	err := verdictDetect(down, errors.New("exit status 1"))
	if !errors.Is(err, ErrNDMDown) {
		t.Fatalf("ndm не ответил - ждём ErrNDMDown: %v", err)
	}
	old := verdictDetect("release: 4.03.C.1.0-1\ncomponents: base,opkg\n", nil)
	if errors.Is(old, ErrNDMDown) || !strings.Contains(old.Error(), "ниже 5.1") {
		t.Fatalf("4.x - семантический отказ, не ErrNDMDown: %v", old)
	}
	nowg := verdictDetect("release: 5.1\ncomponents: base,opkg\n", nil)
	if errors.Is(nowg, ErrNDMDown) || !strings.Contains(nowg.Error(), "WireGuard") {
		t.Fatalf("5.1 без компонента: %v", nowg)
	}
	if err := verdictDetect("release: 5.2\ncomponents: base,opkg,wireguard\n", nil); err != nil {
		t.Fatalf("5.2 с wireguard - detект должен пройти: %v", err)
	}
}

func TestParseVersion(t *testing.T) {
	b := New()
	info := b.parseVersion(versionOut)
	if info.major != 5 || info.minor != 1 {
		t.Fatalf("version = %d.%d", info.major, info.minor)
	}
	for _, c := range []string{"wireguard", "wireguard-server", "opkg", "zerotier"} {
		if !info.components[c] {
			t.Fatalf("component %s not parsed, have %v", c, info.components)
		}
	}
}

func TestParseVersionOldFirmware(t *testing.T) {
	b := New()
	info := b.parseVersion("release: 4.03.C.1.0-1\ncomponents: base,opkg\n")
	if info.major != 4 || info.minor != 3 {
		t.Fatalf("version = %d.%d", info.major, info.minor)
	}
	if info.components["wireguard"] {
		t.Fatal("wireguard must be absent")
	}
}

func TestDeviceName(t *testing.T) {
	for slot, dev := range map[string]string{
		"Wireguard0": "nwg0", "Wireguard12": "nwg12", "Home": "Home",
	} {
		if got := DeviceName(slot); got != dev {
			t.Fatalf("DeviceName(%s) = %s, want %s", slot, got, dev)
		}
	}
}

func TestIfaceEndpoints(t *testing.T) {
	payload := `{"id":"Wireguard7","description":"france-router","wireguard":{"peer":[
		{"public-key":"AAA=","remote-endpoint-address":"203.0.113.10:35091"},
		{"public-key":"BBB=","endpoint":"8.39.125.1:51820"},
		{"public-key":"CCC=","description":"без адреса"},
		{"public-key":"DDD=","remote-endpoint-address":"203.0.113.10:35091"}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rci/show/interface/Wireguard7" {
			w.Write([]byte(payload))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	oldBase := rciBase
	rciBase = srv.URL
	defer func() { rciBase = oldBase }()

	b := New()
	// nwg7 -> Wireguard7 (мапинг DeviceName/slotFromDevice)
	eps, err := b.IfaceEndpoints("nwg7")
	if err != nil {
		t.Fatalf("IfaceEndpoints: %v", err)
	}
	if len(eps) != 2 || eps[0] != "203.0.113.10" || eps[1] != "8.39.125.1" {
		t.Fatalf("eps = %v", eps)
	}
	// не-WG имя - внятная ошибка
	if _, err := b.IfaceEndpoints("eth0"); err == nil {
		t.Fatal("ожидали ошибку на не-слотовом имени")
	}
}

// живой вывод 5.2 Beta 1 (Netcraze Ultra, тестер 2026-10-26): ведущий
// ноль в миноре, sandbox preview - SupportsNativeAWG3 должен узнать 5.2
func TestParseVersion52Beta(t *testing.T) {
	b := New()
	out := `release: 5.02.B.1.0-3
sandbox: preview
title: 5.2 Beta 1
arch: aarch64
components: base,opkg,wireguard,wireguard-server
`
	info := b.parseVersion(out)
	if info.major != 5 || info.minor != 2 {
		t.Fatalf("version = %d.%d, want 5.2", info.major, info.minor)
	}
	if !info.components["wireguard"] {
		t.Fatal("component wireguard not parsed")
	}
}

// сегменты локалки из полного дампа: только Bridge-объекты NDM (живой
// дамп KN-1011: сегменты - Bridge0/Bridge1, WAN - порт) с описаниями;
// WAN-порт, wireguard-слоты /32, ppp и точки доступа (без адреса) - мимо
func TestLanSegments(t *testing.T) {
	ifaces := map[string]rciInterface{
		"Bridge0":          {ID: "Bridge0", Description: "Домашняя сеть", Address: "192.168.3.1", Mask: "255.255.255.0"},
		"Bridge1":          {ID: "Bridge1", Description: "Гостевая сеть", Address: "10.1.30.1", Mask: "255.255.255.0"},
		"Wireguard0":       {ID: "Wireguard0", Description: "vpn", Address: "10.8.0.2", Mask: "255.255.255.255"},
		"Ppp0":             {ID: "Ppp0", Description: "Интернет", Address: "203.0.113.5", Mask: "255.255.255.255"},
		"GigabitEthernet1": {ID: "GigabitEthernet1", Description: "Подключение Ethernet", Address: "203.0.113.109", Mask: "255.255.252.0"},
		"AccessPoint_4":    {ID: "AccessPoint_4", Description: "Гостевой Wi-Fi"},
	}
	out := lanSegments(ifaces)
	if len(out) != 2 {
		t.Fatalf("сегменты: %+v", out)
	}
	if out[0].CIDR != "10.1.30.0/24" || out[0].Iface != "Bridge1" || out[0].Title != "Гостевая сеть" {
		t.Fatalf("гостевой: %+v", out[0])
	}
	if out[1].CIDR != "192.168.3.0/24" || out[1].Iface != "Bridge0" || out[1].Title != "Домашняя сеть" {
		t.Fatalf("домашний: %+v", out[1])
	}
}

// TestAddressStepsDualStack - NDM-команды адресов слота: IPv4-only
// (прежнее поведение), dual-stack (v6 добавляется после v4, префиксы
// проставляются), v6 с собственным префиксом - как есть.
func TestAddressStepsDualStack(t *testing.T) {
	v4only := addressSteps("Wireguard3", wgconf.Config{Addresses: []string{"172.16.0.2"}})
	if len(v4only) != 3 || v4only[1] != "interface Wireguard3 ip address 172.16.0.2/32" || v4only[2] != "interface Wireguard3 no ipv6 address" {
		t.Fatalf("IPv4-only шаги: %v", v4only)
	}
	dual := addressSteps("Wireguard3", wgconf.Config{Addresses: []string{"172.16.0.2/32", "2606:4700:110:8b74::1"}})
	want := []string{
		"interface Wireguard3 no ip address",
		"interface Wireguard3 ip address 172.16.0.2/32",
		"interface Wireguard3 no ipv6 address",
		"interface Wireguard3 ipv6 address 2606:4700:110:8b74::1/128",
	}
	if strings.Join(dual, "\n") != strings.Join(want, "\n") {
		t.Fatalf("dual-stack шаги:\nполучено: %v\nожидалось: %v", dual, want)
	}
	pfx := addressSteps("Wireguard9", wgconf.Config{Addresses: []string{"2001:db8::1/64"}})
	if len(pfx) != 2 || pfx[1] != "interface Wireguard9 ipv6 address 2001:db8::1/64" {
		t.Fatalf("v6 с префиксом: %v", pfx)
	}
}

func TestAllowedIPStepsClearsStaleIPv6(t *testing.T) {
	peer := "interface Wireguard3 wireguard peer PUB"
	got := allowedIPSteps(peer, []string{"0.0.0.0/0", "2001:db8::/32", "2001:db8:1::/48"})
	want := []string{
		peer + " no allow-ips ::/0",
		peer + " allow-ips 2001:db8::/32",
		peer + " allow-ips 2001:db8:1::/48",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("allowed IP steps = %v, want %v", got, want)
	}
	got = allowedIPSteps(peer, []string{"0.0.0.0/0"})
	if len(got) != 1 || got[0] != peer+" no allow-ips ::/0" {
		t.Fatalf("IPv4-only update must clear stale IPv6 route: %v", got)
	}
}

func TestApplyReplacesExistingPeerToClearStaleAllowedIPs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"Wireguard0","wireguard":{"peer":[{"public-key":"PUB"}]}}`))
	}))
	defer server.Close()
	oldBase := rciBase
	rciBase = server.URL
	t.Cleanup(func() { rciBase = oldBase })
	var commands []string
	b := &Backend{ndmcFn: func(command string) (string, error) {
		commands = append(commands, command)
		return "", nil
	}}
	err := b.Apply(store.Pool{
		Name: "test",
		Settings: store.PoolSettings{KeeneticSlot: "Wireguard0"},
	}, wgconf.Config{
		PrivateKey: "PRIVATE",
		Peer: wgconf.Peer{PublicKey: "PUB", EndpointHost: "192.0.2.1", EndpointPort: 51820},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "interface Wireguard0 no wireguard peer PUB"
	for _, command := range commands {
		if command == want {
			return
		}
	}
	t.Fatalf("Apply did not remove the existing peer before re-adding it; commands: %v", commands)
}

// precondition выката rev27+ на Кинетик (слово владельца): ndm не строит
// ядровых маршрутов из allow-ips, без пина v6-проба врала «unreachable»
func TestApplyPinsIPv6ProbeRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"Wireguard0","wireguard":{"peer":[]}}`))
	}))
	defer server.Close()
	oldBase := rciBase
	rciBase = server.URL
	t.Cleanup(func() { rciBase = oldBase })
	var pins [][]string
	b := &Backend{
		ndmcFn: func(string) (string, error) { return "", nil },
		ipRun: func(args ...string) (string, error) {
			pins = append(pins, args)
			return "", nil
		},
	}
	err := b.Apply(store.Pool{
		Name: "test",
		Settings: store.PoolSettings{
			KeeneticSlot: "Wireguard0",
			ProbeV6:      &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2001:4860:4860::8844"},
		},
	}, wgconf.Config{
		PrivateKey: "PRIVATE",
		Addresses:  []string{"10.2.0.3/32", "fd00::1/128"},
		Peer:       wgconf.Peer{PublicKey: "PUB", EndpointHost: "192.0.2.1", EndpointPort: 51820},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 1 || strings.Join(pins[0], " ") != "ip -6 route replace 2001:4860:4860::8844 dev nwg0" {
		t.Fatalf("v6 probe pin missing or wrong: %v", pins)
	}
}

func TestApplySkipsIPv6PinWithoutV6Targets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"Wireguard0","wireguard":{"peer":[]}}`))
	}))
	defer server.Close()
	oldBase := rciBase
	rciBase = server.URL
	t.Cleanup(func() { rciBase = oldBase })
	var pins [][]string
	b := &Backend{
		ndmcFn: func(string) (string, error) { return "", nil },
		ipRun: func(args ...string) (string, error) {
			pins = append(pins, args)
			return "", nil
		},
	}
	err := b.Apply(store.Pool{
		Name:     "test",
		Settings: store.PoolSettings{KeeneticSlot: "Wireguard0"},
	}, wgconf.Config{
		PrivateKey: "PRIVATE",
		Addresses:  []string{"10.2.0.3/32"},
		Peer:       wgconf.Peer{PublicKey: "PUB", EndpointHost: "192.0.2.1", EndpointPort: 51820},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 0 {
		t.Fatalf("v4-only config must not pin v6 routes: %v", pins)
	}
}

// прод-Кинетик 17.12: ndm отвечает argument parse error на очистку
// устаревшего ::/0 - Apply обязан продолжить и дойти до save
func TestApplyToleratesStaleV6ClearRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"Wireguard0","wireguard":{"peer":[]}}`))
	}))
	defer server.Close()
	oldBase := rciBase
	rciBase = server.URL
	t.Cleanup(func() { rciBase = oldBase })
	var commands []string
	b := &Backend{ndmcFn: func(command string) (string, error) {
		commands = append(commands, command)
		if strings.HasSuffix(command, "no allow-ips ::/0") {
			return command, errors.New(`argument parse error.`)
		}
		return "", nil
	}}
	err := b.Apply(store.Pool{
		Name:     "test",
		Settings: store.PoolSettings{KeeneticSlot: "Wireguard0"},
	}, wgconf.Config{
		PrivateKey: "PRIVATE",
		Peer:       wgconf.Peer{PublicKey: "PUB", EndpointHost: "192.0.2.1", EndpointPort: 51820},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) == 0 || commands[len(commands)-1] != "system configuration save" {
		t.Fatalf("apply aborted on stale ::/0 clear rejection; commands: %v", commands)
	}
}

func TestApplyFailsClosedWhenExistingPeerStateCannotBeRead(t *testing.T) {	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	oldBase := rciBase
	rciBase = server.URL
	t.Cleanup(func() { rciBase = oldBase })
	var commands []string
	b := &Backend{ndmcFn: func(command string) (string, error) {
		commands = append(commands, command)
		return "", errors.New("state unavailable")
	}}
	err := b.Apply(store.Pool{
		Name: "test",
		Settings: store.PoolSettings{KeeneticSlot: "Wireguard0"},
	}, wgconf.Config{
		PrivateKey: "PRIVATE",
		Peer: wgconf.Peer{PublicKey: "PUB", EndpointHost: "192.0.2.1", EndpointPort: 51820},
	})
	if err == nil {
		t.Fatal("Apply continued without reading the existing peer state")
	}
	if len(commands) != 1 || commands[0] != "show interface Wireguard0" {
		t.Fatalf("Apply attempted configuration without a readable current state: %v", commands)
	}
}

// TestRciPing - 200 проходит, 401 с телом ndm отдаётся как ошибка
// (прошивки 5.2+ без токена, NDM-4515)
func TestRciPing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rci/show/version" {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("X-NDMA-TKN") == "" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":{"code":"4515","message":"authentication failed"}}`))
			return
		}
		w.Write([]byte(`{"Version":{"release":"5.2"}}`))
	}))
	defer srv.Close()
	oldBase := rciBase
	rciBase = srv.URL
	defer func() { rciBase = oldBase }()

	b := New()
	if err := b.RciPing(); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("ping без токена: %v, ожидали 401", err)
	}
	b.SetTokenProvider(func() string { return "tkn" })
	if err := b.RciPing(); err != nil {
		t.Fatalf("ping с токеном: %v", err)
	}
}
