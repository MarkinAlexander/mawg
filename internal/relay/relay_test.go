package relay

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"mawg/internal/platform"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
)

// ---- парсинг и компиляция правил ----

func TestParseSourceTarget(t *testing.T) {
	p, err := ParseSource("149.154.175.100/32")
	if err != nil || p.String() != "149.154.175.100/32" {
		t.Fatalf("CIDR: %v %v", p, err)
	}
	p, err = ParseSource("149.154.175.55")
	if err != nil || p.String() != "149.154.175.55/32" {
		t.Fatalf("чистый IP должен канонизироваться в /32: %v %v", p, err)
	}
	if _, err := ParseSource("2001:b28:f23d:f003::a"); err == nil {
		t.Fatal("IPv6-источник должен отклоняться в первой версии")
	}
	if _, err := ParseSource("не адрес"); err == nil {
		t.Fatal("мусор должен отклоняться")
	}
	if _, err := ParseTarget("2001:b28:f23d:f003::a"); err != nil {
		t.Fatalf("IPv6-цель: %v", err)
	}
	if _, err := ParseTarget("149.154.175.100"); err != nil {
		t.Fatalf("IPv4-цель: %v", err)
	}
	if _, err := ParseTarget(""); err == nil {
		t.Fatal("пустая цель должна отклоняться")
	}
}

func TestCompileRulesOrderAndOff(t *testing.T) {
	off := false
	rules := []store.OverrideRule{
		{Sources: []string{"10.0.0.1"}, Target: "2001:db8::1"},
		{On: &off, Sources: []string{"10.0.0.2"}, Target: "2001:db8::2"},
		{Sources: []string{"10.0.0.0/24"}, Target: "192.0.2.1"},
	}
	compiled, err := CompileRules("p", rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(compiled) != 2 { // выключенное правило пропущено
		t.Fatalf("ожидали 2 активных правила, получили %d", len(compiled))
	}
	if compiled[0].target.String() != "2001:db8::1" || compiled[1].poolID != "p" {
		t.Fatalf("порядок/пул: %+v", compiled)
	}
	if _, err := CompileRules("p", []store.OverrideRule{{Sources: nil, Target: "x"}}); err == nil {
		t.Fatal("правило без источников должно отклоняться")
	}
	if _, err := CompileRules("p", []store.OverrideRule{{Sources: []string{"10.0.0.1"}, Target: "мусор"}}); err == nil {
		t.Fatal("невалидная цель должна отклоняться")
	}
}

func TestStaticResolverFirstMatchAndPort(t *testing.T) {
	rules := []compiledRule{
		{sources: []netip.Prefix{netip.MustParsePrefix("149.154.167.0/24")}, target: netip.MustParseAddr("2001:67c:4e8:f002::a"), poolID: "wide"},
		{sources: []netip.Prefix{netip.MustParsePrefix("149.154.167.151/32")}, target: netip.MustParseAddr("2001:67c:4e8:f004::a"), poolID: "exact"},
	}
	r := NewStaticResolver(rules)
	// первое подходящее правило побеждает (порядок значим)
	tgt, err := r.Resolve(netip.MustParseAddrPort("149.154.167.151:443"))
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Address.String() != "[2001:67c:4e8:f002::a]:443" {
		t.Fatalf("оригинальный порт должен сохраняться, первое правило - побеждать: %v", tgt)
	}
	if tgt.PoolID != "wide" {
		t.Fatalf("пул: %v", tgt)
	}
	if _, err := r.Resolve(netip.MustParseAddrPort("8.8.8.8:53")); !errors.Is(err, ErrNoRule) {
		t.Fatalf("адрес вне таблицы должен отклоняться: %v", err)
	}
	// SetRules подменяет таблицу атомарно, старые соединения не затронуты
	r.SetRules(nil)
	if _, err := r.Resolve(netip.MustParseAddrPort("149.154.167.151:443")); !errors.Is(err, ErrNoRule) {
		t.Fatal("после очистки таблицы резолв должен падать")
	}
}

func TestPrefixesIntersect(t *testing.T) {
	a := netip.MustParsePrefix("149.154.167.0/24")
	b := netip.MustParsePrefix("149.154.167.151/32")
	c := netip.MustParsePrefix("10.0.0.0/24")
	if !prefixesIntersect(a, b) || !prefixesIntersect(b, a) {
		t.Fatal("/24 и вложенный /32 пересекаются")
	}
	if prefixesIntersect(a, c) {
		t.Fatal("несвязанные подсети не пересекаются")
	}
	d := netip.MustParsePrefix("149.154.175.0/24")
	if prefixesIntersect(a, d) {
		t.Fatal("разные /24 не пересекаются")
	}
}

func TestCheckOverrideConflicts(t *testing.T) {
	// разные пулы, пересекающийся источник - конфликт
	err := CheckOverrideConflicts(map[string][]store.OverrideRule{
		"p1": {{Sources: []string{"149.154.167.0/24"}, Target: "2001:db8::1"}},
		"p2": {{Sources: []string{"149.154.167.151/32"}, Target: "2001:db8::2"}},
	})
	if err == nil || !strings.Contains(err.Error(), "конфликт") {
		t.Fatalf("ожидали конфликт, получили %v", err)
	}
	// один пул - не конфликт даже при пересечении
	err = CheckOverrideConflicts(map[string][]store.OverrideRule{
		"p1": {
			{Sources: []string{"149.154.167.0/24"}, Target: "2001:db8::1"},
			{Sources: []string{"149.154.167.151/32"}, Target: "2001:db8::2"},
		},
	})
	if err != nil {
		t.Fatalf("пересечение внутри пула допустимо: %v", err)
	}
	// разные пулы, непересекающиеся источники - ок
	err = CheckOverrideConflicts(map[string][]store.OverrideRule{
		"p1": {{Sources: []string{"149.154.167.0/24"}, Target: "2001:db8::1"}},
		"p2": {{Sources: []string{"149.154.175.0/24"}, Target: "2001:db8::2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCompileInterceptDedup(t *testing.T) {
	specs, err := CompileIntercept([]PoolRules{
		{PoolID: "p1", Enabled: true, Sources: []string{"149.154.175.100", "10.0.0.0/24"}},
		{PoolID: "p2", Enabled: false, Sources: []string{"8.8.8.8"}},
		{PoolID: "p3", Enabled: true, Sources: []string{"10.0.0.0/24"}}, // дубль
	}, 9050)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 2 {
		t.Fatalf("дубликаты должны схлопываться, выключенный пул - пропускаться: %v", specs)
	}
	if specs[0].Port != 9050 {
		t.Fatalf("порт: %v", specs[0])
	}
}

// ---- Keenetic-перехватчик ----

// iptFixture - канонический iptables: -S пустой, -C падает (jump'а нет),
// вызовы записываются для проверок.
func iptFixture() (func(args ...string) (string, error), *[]string) {
	var calls []string
	state := map[string][]string{} // цепочка MAWG_OVERRIDE -> правила
	run := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-N MAWG_OVERRIDE"):
			return "", nil
		case strings.Contains(joined, "-C PREROUTING"):
			if len(state["jump"]) > 0 {
				return "", nil
			}
			return "", errors.New("iptables: No chain/target/match by that name")
		case strings.Contains(joined, "-I PREROUTING 1 -j MAWG_OVERRIDE"):
			state["jump"] = []string{"1"}
			return "", nil
		case strings.Contains(joined, "-S MAWG_OVERRIDE"):
			var b strings.Builder
			for _, r := range state[overrideChain] {
				b.WriteString("-A " + overrideChain + " " + r + "\n")
			}
			return b.String(), nil
		case strings.Contains(joined, "-D "+overrideChain+" "):
			rule := strings.TrimPrefix(strings.SplitN(joined, "-D "+overrideChain+" ", 2)[1], "")
			for i, r := range state[overrideChain] {
				if r == rule {
					state[overrideChain] = append(state[overrideChain][:i], state[overrideChain][i+1:]...)
					break
				}
			}
			return "", nil
		case strings.Contains(joined, "-A "+overrideChain+" "):
			state[overrideChain] = append(state[overrideChain], strings.TrimPrefix(joined, "-t nat -A "+overrideChain+" "))
			return "", nil
		}
		return "", nil
	}
	return run, &calls
}

func TestKeeneticInterceptorApplyDiff(t *testing.T) {
	run, calls := iptFixture()
	k := NewKeeneticInterceptor(run, func() ([]platform.LocalSubnet, error) {
		return []platform.LocalSubnet{{CIDR: "192.168.1.0/24"}}, nil
	})
	specs := []InterceptSpec{{Source: netip.MustParsePrefix("149.154.175.100/32"), Port: 9050}}
	if err := k.Apply(specs); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(*calls, "\n")
	if !strings.Contains(joined, "-I PREROUTING 1 -j MAWG_OVERRIDE") {
		t.Fatal("jump должен ставиться в начало PREROUTING")
	}
	if !strings.Contains(joined, "-A MAWG_OVERRIDE -s 192.168.1.0/24 -d 149.154.175.100 -p tcp -j REDIRECT --to-ports 9050") {
		t.Fatalf("правило REDIRECT не поставлено:\n%s", joined)
	}
	// повторный Apply с тем же набором - без мутаций правил
	before := len(*calls)
	if err := k.Apply(specs); err != nil {
		t.Fatal(err)
	}
	for _, c := range (*calls)[before:] {
		if strings.Contains(c, "-D ") || strings.Contains(c, "-A "+overrideChain+" ") {
			t.Fatalf("идемпотентный Apply мутирует правила: %s", c)
		}
	}
	// смена набора: старое правило снимается, новое ставится
	specs2 := []InterceptSpec{{Source: netip.MustParsePrefix("149.154.175.55/32"), Port: 9050}}
	if err := k.Apply(specs2); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(*calls, "\n")
	if !strings.Contains(joined, "-D "+overrideChain+" -s 192.168.1.0/24 -d 149.154.175.100") {
		t.Fatal("устаревшее правило не снято")
	}
	if !strings.Contains(joined, "-d 149.154.175.55") {
		t.Fatal("новое правило не поставлено")
	}
	// пустое множество - снос
	if err := k.Apply(nil); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(*calls, "\n")
	if !strings.Contains(joined, "-D PREROUTING -j MAWG_OVERRIDE") || !strings.Contains(joined, "-X MAWG_OVERRIDE") {
		t.Fatal("Remove не снял jump/цепочку")
	}
}

func TestKeeneticInterceptorNoSubnets(t *testing.T) {
	run, _ := iptFixture()
	k := NewKeeneticInterceptor(run, func() ([]platform.LocalSubnet, error) {
		return nil, nil // роутер без описанных LAN
	})
	err := k.Apply([]InterceptSpec{{Source: netip.MustParsePrefix("10.0.0.1/32"), Port: 9050}})
	if err == nil {
		t.Fatal("без LAN-сегментов перехват не ставится")
	}
}

// ---- OpenWrt-перехватчик ----

func TestOpenwrtInterceptorApply(t *testing.T) {
	var applied string
	table := false
	exec := func(args []string, stdin string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case joined == "list table ip mawg_override":
			if !table {
				return "", errors.New("Error: No such file or directory")
			}
			return applied, nil // вывод list = применённый скрипт (нормализация сравнит правила)
		case joined == "-f -":
			applied = stdin
			table = true
			return "", nil
		case joined == "delete table ip mawg_override":
			table = false
			applied = ""
			return "", nil
		}
		return "", nil
	}
	o := NewOpenwrtInterceptor(exec, func() ([]platform.LocalSubnet, error) {
		return []platform.LocalSubnet{{CIDR: "192.168.1.0/24", Iface: "br-lan"}}, nil
	})
	specs := []InterceptSpec{{Source: netip.MustParsePrefix("149.154.175.100/32"), Port: 9050}}
	if err := o.Apply(specs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(applied, "table ip mawg_override") ||
		!strings.Contains(applied, "type nat hook prerouting priority dstnat") ||
		!strings.Contains(applied, "ip saddr 192.168.1.0/24 ip daddr 149.154.175.100 meta l4proto tcp redirect to :9050") {
		t.Fatalf("скрипт некорректен:\n%s", applied)
	}
	// повторный Apply - без пересборки
	before := applied
	if err := o.Apply(specs); err != nil {
		t.Fatal(err)
	}
	if applied != before {
		t.Fatal("идемпотентный Apply пересобрал таблицу")
	}
	// смена правил - пересборка
	if err := o.Apply([]InterceptSpec{{Source: netip.MustParsePrefix("10.0.0.0/24"), Port: 9050}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(applied, "10.0.0.0/24") {
		t.Fatal("новое правило не применено")
	}
	if err := o.Apply(nil); err != nil {
		t.Fatal(err)
	}
	if table {
		t.Fatal("таблица не снята")
	}
}

// TestOpenwrtInterceptorStableDiff - регрессия live-багов OpenWrt 25.12:
// (1) nft -f не заменяет цепочку, а дописывает в неё правила;
// (2) nft list не показывает полную маску /32. Вместе они давали
// пересборку таблицы каждый housekeeping-тик с удвоением правил.
// Фейк-исполнитель моделирует обе семантики.
func TestOpenwrtInterceptorStableDiff(t *testing.T) {
	var chainRules []string
	table := false
	exec := func(args []string, stdin string) (string, error) {
		switch strings.Join(args, " ") {
		case "list table ip mawg_override":
			if !table {
				return "", errors.New("Error: No such file or directory")
			}
			var b strings.Builder
			b.WriteString("table ip mawg_override {\n	chain prerouting {\n		type nat hook prerouting priority dstnat; policy accept;\n")
			for _, r := range chainRules {
				// реальный nft list не показывает полную маску /32
				b.WriteString("		" + strings.ReplaceAll(r, "/32 ", " ") + "\n")
			}
			b.WriteString("	}\n}\n")
			return b.String(), nil
		case "-f -":
			// nft -f дописывает правила в существующую цепочку
			for _, line := range strings.Split(stdin, "\n") {
				line = strings.TrimSpace(line)
				if strings.Contains(line, "redirect to :") {
					chainRules = append(chainRules, line)
				}
			}
			table = true
			return "", nil
		case "delete table ip mawg_override":
			table = false
			chainRules = nil
			return "", nil
		}
		return "", nil
	}
	o := NewOpenwrtInterceptor(exec, func() ([]platform.LocalSubnet, error) {
		return []platform.LocalSubnet{{CIDR: "192.168.1.0/24", Iface: "br-lan"}}, nil
	})
	specs := []InterceptSpec{{Source: netip.MustParsePrefix("149.154.175.100/32"), Port: 9050}}
	// серия Apply одного набора: таблица стабильна, пересборок нет
	for i := 0; i < 3; i++ {
		if err := o.Apply(specs); err != nil {
			t.Fatal(err)
		}
	}
	if len(chainRules) != 1 {
		t.Fatalf("правила удвоились после повторных Apply: %d (%v)", len(chainRules), chainRules)
	}
	// смена правил - пересборка без дубликатов
	specs2 := []InterceptSpec{{Source: netip.MustParsePrefix("10.0.0.0/24"), Port: 9050}}
	if err := o.Apply(specs2); err != nil {
		t.Fatal(err)
	}
	if len(chainRules) != 1 || !strings.Contains(chainRules[0], "10.0.0.0/24") {
		t.Fatalf("смена правил некорректна: %v", chainRules)
	}
	// возврат к прежнему набору - снова стабильно
	if err := o.Apply(specs); err != nil {
		t.Fatal(err)
	}
	if len(chainRules) != 1 {
		t.Fatalf("возврат к набору удвоил правила: %v", chainRules)
	}
}

// ---- маршруты ----

func TestRouteSyncApplyClear(t *testing.T) {
	var calls []string
	failExists := false
	run := func(name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if failExists && strings.Contains(strings.Join(args, " "), "add") {
			return "RTNETLINK answers: File exists", errors.New("exit 2")
		}
		return "", nil
	}
	rs := NewRouteSync(run)
	desired := map[string]string{
		"2001:b28:f23d:f003::a/128": "nwg3",
		"149.154.175.100/32":        "nwg3",
	}
	if err := rs.Apply(desired); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "ip route -6 add 2001:b28:f23d:f003::a/128 dev nwg3") {
		t.Fatalf("IPv6-маршрут не поставлен:\n%s", joined)
	}
	if !strings.Contains(joined, "ip route add 149.154.175.100/32 dev nwg3") {
		t.Fatalf("IPv4-маршрут не поставлен:\n%s", joined)
	}
	// повторный Apply без изменений - ни одной команды
	before := len(calls)
	if err := rs.Apply(desired); err != nil {
		t.Fatal(err)
	}
	if len(calls) != before {
		t.Fatal("идемпотентный Apply мутирует маршруты")
	}
	// «File exists» - не ошибка (маршрут уже есть, например после падения mawg)
	failExists = true
	rs2 := NewRouteSync(run)
	if err := rs2.Apply(desired); err != nil {
		t.Fatalf("File exists должен переживаться: %v", err)
	}
	// устаревший маршрут снимается, Clear - полный снос
	if err := rs.Apply(map[string]string{"149.154.175.100/32": "nwg3"}); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(calls, "\n")
	if !strings.Contains(joined, "ip route -6 del 2001:b28:f23d:f003::a/128 dev nwg3") {
		t.Fatal("устаревший IPv6-маршрут не снят")
	}
	if err := rs.Clear(); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(calls, "\n")
	if !strings.Contains(joined, "ip route del 149.154.175.100/32 dev nwg3") {
		t.Fatal("Clear не снял маршрут")
	}
}

// ---- TCP relay ----

func TestServerProxy(t *testing.T) {
	original := netip.MustParseAddrPort("149.154.175.100:443")
	rules := []compiledRule{
		{sources: []netip.Prefix{netip.MustParsePrefix("149.154.175.100/32")}, target: netip.MustParseAddr("2001:b28:f23d:f003::a"), poolID: "warp"},
	}
	var dialDevice string
	var dialTarget netip.AddrPort
	srv := &Server{
		Resolver: NewStaticResolver(rules),
		Device:   func(poolID string) (string, bool) { return "nwg3", poolID == "warp" },
		Port:     0,
		slots:    make(chan struct{}, maxConns), // handle вызывается напрямую, без Start
		lookupDst: func(net.Conn) (netip.AddrPort, error) { return original, nil },
	}
	// исходящее соединение: конец пайпа отдаём тесту, второй - эхо-сервер
	srv.dialFn = func(ctx context.Context, device string, tgt netip.AddrPort) (net.Conn, error) {
		dialDevice, dialTarget = device, tgt
		a, b := net.Pipe()
		go func() {
			buf := make([]byte, 64)
			for {
				n, err := b.Read(buf)
				if err != nil {
					_ = b.Close()
					return
				}
				_, _ = b.Write(buf[:n]) // эхо
			}
		}()
		return a, nil
	}
	client, servConn := net.Pipe()
	go srv.handle(servConn)
	go func() {
		_, _ = client.Write([]byte("ping"))
	}()
	buf := make([]byte, 16)
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := client.Read(buf)
	if err != nil || string(buf[:n]) != "ping" {
		t.Fatalf("эхо не дошло (данные не прошли через relay): %q %v", buf[:n], err)
	}
	if dialDevice != "nwg3" || dialTarget.String() != "[2001:b28:f23d:f003::a]:443" {
		t.Fatalf("dial: %s %v (оригинальный порт должен сохраняться)", dialDevice, dialTarget)
	}
	if srv.Stats.OK.Load() != 1 || srv.Stats.Failed.Load() != 0 {
		t.Fatalf("счётчики: OK=%d Failed=%d", srv.Stats.OK.Load(), srv.Stats.Failed.Load())
	}
	client.Close()
}

func TestServerRejects(t *testing.T) {
	// адрес вне таблицы правил: отказ, dial не вызывается
	srv := &Server{
		Resolver:  NewStaticResolver(nil),
		Device:    func(string) (string, bool) { return "nwg3", true },
		Port:      0,
		slots:     make(chan struct{}, maxConns),
		lookupDst: func(net.Conn) (netip.AddrPort, error) {
			return netip.MustParseAddrPort("8.8.8.8:53"), nil
		},
		dialFn: func(context.Context, string, netip.AddrPort) (net.Conn, error) {
			t.Fatal("dial не должен вызываться при отклонении соединения")
			return nil, nil
		},
	}
	client, servConn := net.Pipe()
	done := make(chan struct{})
	go func() { srv.handle(servConn); close(done) }()
	_ = client.Close()
	<-done
	if srv.Stats.Failed.Load() != 1 {
		t.Fatalf("отказ должен считаться: Failed=%d", srv.Stats.Failed.Load())
	}
	// пул недоступен (fail closed): dial не вызывается
	srv2 := &Server{
		Resolver: NewStaticResolver([]compiledRule{
			{sources: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}, target: netip.MustParseAddr("2001:db8::1"), poolID: "gone"},
		}),
		Device:   func(string) (string, bool) { return "", false },
		Port:     0,
		slots:    make(chan struct{}, maxConns),
		lookupDst: func(net.Conn) (netip.AddrPort, error) {
			return netip.MustParseAddrPort("10.0.0.1:80"), nil
		},
		dialFn: func(context.Context, string, netip.AddrPort) (net.Conn, error) {
			t.Fatal("при недоступном пуле dial не вызывается (неявного выхода в WAN нет)")
			return nil, nil
		},
	}
	c2, s2 := net.Pipe()
	done2 := make(chan struct{})
	go func() { srv2.handle(s2); close(done2) }()
	_ = c2.Close()
	<-done2
	if srv2.Stats.Failed.Load() != 1 {
		t.Fatal("недоступный пул должен считаться отказом")
	}
}

// ---- менеджер ----

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestManagerSyncLifecycle(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := st.Settings()
	s.RelayPort = freePort(t)
	if err := st.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("warp", store.PoolSettings{
		Platform:     store.PlatformKeenetic,
		KeeneticSlot: "Wireguard3",
		Override: &store.OverrideSettings{
			Enabled: true,
			Rules: []store.OverrideRule{
				{Sources: []string{"149.154.175.100/32"}, Target: "2001:b28:f23d:f003::a"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.MutateState("warp", func(ps *store.PoolState) { ps.ActiveFile = "c1.conf" }); err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	fb.NameOverride = store.PlatformKeenetic
	fb.SubnetsOverride = []platform.LocalSubnet{{CIDR: "192.168.1.0/24"}}
	var iptCalls []string
	jump := false // -C PREROUTING падает, пока jump не поставлен (как настоящий iptables)
	m := NewManager(st, fb, nil)
	m.iptRun = func(args ...string) (string, error) {
		iptCalls = append(iptCalls, strings.Join(args, " "))
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "-C PREROUTING") && !jump {
			return "", errors.New("iptables: No chain/target/match by that name")
		}
		if strings.Contains(joined, "-I PREROUTING 1 -j MAWG_OVERRIDE") {
			jump = true
		}
		return "", nil
	}
	var routeCalls []string
	m.runCmd = func(name string, args ...string) (string, error) {
		routeCalls = append(routeCalls, name+" "+strings.Join(args, " "))
		return "", nil
	}
	if err := m.Sync(); err != nil {
		t.Fatal(err)
	}
	snap := m.Snapshot()
	if !snap.Running || snap.Port != s.RelayPort {
		t.Fatalf("relay не запущен: %+v", snap)
	}
	if len(snap.Pools) != 1 || snap.Pools[0] != "warp" {
		t.Fatalf("пулы в снимке: %+v", snap)
	}
	joined := strings.Join(iptCalls, "\n")
	if !strings.Contains(joined, "-I PREROUTING 1 -j MAWG_OVERRIDE") ||
		!strings.Contains(joined, "--to-ports "+strconv.Itoa(s.RelayPort)) {
		t.Fatalf("перехват не применён:\n%s", joined)
	}
	joinedR := strings.Join(routeCalls, "\n")
	if !strings.Contains(joinedR, "ip route -6 add 2001:b28:f23d:f003::a/128 dev nwg3") {
		t.Fatalf("маршрут не поставлен:\n%s", joinedR)
	}
	// резолвер живой: правило работает
	tgt, err := m.resolver.Resolve(netip.MustParseAddrPort("149.154.175.100:443"))
	if err != nil || tgt.PoolID != "warp" {
		t.Fatalf("резолвер: %v %+v", err, tgt)
	}
	// отключение: правило снимается, relay останавливается
	p, _ := st.Pool("warp")
	p.Settings.Override.Enabled = false
	if err := st.UpdatePool("warp", p.Settings); err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(); err != nil {
		t.Fatal(err)
	}
	snap = m.Snapshot()
	if snap.Running {
		t.Fatal("relay должен быть остановлен после отключения")
	}
	joined = strings.Join(iptCalls, "\n")
	if !strings.Contains(joined, "-X MAWG_OVERRIDE") {
		t.Fatal("правила перехвата не сняты при отключении")
	}
	joinedR = strings.Join(routeCalls, "\n")
	if !strings.Contains(joinedR, "del 2001:b28:f23d:f003::a/128") {
		t.Fatal("маршруты не сняты при отключении")
	}
	m.Stop()
}