package rotator

import (
	"errors"
	"testing"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/platform"
	"mawg/internal/platform/fake"
	"mawg/internal/store"
)

func TestIPv6GroupPolicySwitchesOnlyThatGroupToCapableBackup(t *testing.T) {
	mt, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "nwg2", Enable: true,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	policy := store.GroupPolicy{OnDead: store.PolicyIface, Iface: "tun9"}
	if err := st.SetGroupPolicy("g1", &policy); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceProbeV6("tun9", &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2001:4860:4860::8844"}); err != nil {
		t.Fatal(err)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	fb.DeviceProbe["tun9"] = fake.DevProbe{OK: true, RTTms: 40}
	e := newEngine(st.Store, fb, cl, mtURL)
	e.checkPool("proton")
	cl.Add(20 * time.Second)
	e.checkPool("proton")
	e.invalidateIPv6Routes()
	e.refreshProbeStatus("tun9")
	waitForIPv6Status(t, e, "tun9", IPv6StatusOK)
	rotations := st.State("proton").Rotations

	e.checkGroupPolicies()
	ovA := mt.group("g1").IpOverride
	t.Logf("after CP1: iface=%s ovrEnabled=%v polFails=%v degraded=%v", mt.group("g1").Interface, ovA != nil && ovA.Enabled, e.polFails["g1"], st.Store.DegradedGroups())
	e.checkGroupPolicies()
	ovB := mt.group("g1").IpOverride
	t.Logf("after CP2: iface=%s ovrEnabled=%v polFails=%v degraded=%v", mt.group("g1").Interface, ovB != nil && ovB.Enabled, e.polFails["g1"], st.Store.DegradedGroups())
	if got := mt.group("g1").Interface; got != "tun9" {
		t.Fatalf("IPv6 group should move to a route-capable, probed backup: interface=%q", got)
	}
	if got := st.State("proton").Rotations; got != rotations {
		t.Fatalf("group-specific IPv6 failure rotated the whole pool: %d -> %d", rotations, got)
	}
}

func TestRestoreDisabledIPv6GroupWaitsForRouteData(t *testing.T) {
	mt, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "nwg2", Enable: false,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	p := st.Store.Pools()[0]
	st.Store.MutateState(p.Name, func(state *store.PoolState) {
		state.DisabledGroups = []string{"g1"}
	})
	fb.IPv6RoutesErr = errors.New("boom")
	e := newEngine(st.Store, fb, cl, mtURL)

	// нет снапшота маршрутов - решения нет, группа ждёт (слово
	// владельца 17.12.2026: последним шансом переводят только по
	// доказанному отсутствию v6)
	if e.restoreGroups(p, st.Store.State(p.Name)) {
		t.Fatal("restore must stay pending while the route snapshot is unavailable")
	}
	if mt.group("g1").Enable {
		t.Fatal("IPv6 group was enabled without any route data")
	}
	if got := st.Store.State(p.Name).DisabledGroups; len(got) != 1 || got[0] != "g1" {
		t.Fatalf("disabled group state must remain pending, got %v", got)
	}
}

func TestRestoreDisabledIPv6GroupLastChanceOnV4OnlyPool(t *testing.T) {
	// пул ожил без v6: выключенная группа мертва целиком, живой v4 для
	// остальных подсетей лучше (слово владельца 17.12.2026) - включаем
	// последним шансом, привязка при этом деактивируется
	mt, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "nwg2", Enable: false,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	p := st.Store.Pools()[0]
	st.Store.MutateState(p.Name, func(state *store.PoolState) {
		state.DisabledGroups = []string{"g1"}
	})
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	e := newEngine(st.Store, fb, cl, mtURL)

	if !e.restoreGroups(p, st.Store.State(p.Name)) {
		t.Fatal("v4-only pool is a last chance: restore must complete")
	}
	if !mt.group("g1").Enable {
		t.Fatal("group stayed disabled on a live v4-only pool")
	}
	if got := st.Store.State(p.Name).DisabledGroups; len(got) != 0 {
		t.Fatalf("disabled group state was not cleared: %v", got)
	}
}

func TestRestoreDegradedKeepsV6BackupUntilBothSidesBroken(t *testing.T) {
	// группа на v6-готовом запасном: исходник без рабочего v6 её не
	// забирает (привязка живёт на запасном); когда и запасной без v6 -
	// возвращают последним шансом, терять привязку нечего
	mt, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "tun9", Enable: true,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	policy := store.GroupPolicy{OnDead: store.PolicyIface, Iface: "tun9"}
	if err := st.SetGroupPolicy("g1", &policy); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceProbeV6("tun9", &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2001:4860:4860::8844"}); err != nil {
		t.Fatal(err)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	fb.DeviceProbe["tun9"] = fake.DevProbe{OK: true, RTTms: 40}
	st.Store.MutateDegraded(func(m map[string]store.DegradedGroup) {
		m["g1"] = store.DegradedGroup{OrigIface: "nwg2", Mode: store.PolicyIface}
	})
	e := newEngine(st.Store, fb, cl, mtURL)
	e.checkPool("proton")
	e.refreshProbeStatus("tun9")
	waitForIPv6Status(t, e, "tun9", IPv6StatusOK)

	if e.restoreDegraded("nwg2") {
		t.Fatal("degraded group must stay on the v6-capable backup while the original has no IPv6")
	}
	if got := mt.group("g1").Interface; got != "tun9" {
		t.Fatalf("group was taken from a working v6 backup to a v4-only original: %q", got)
	}

	fb.IPv6RoutesOverride = nil
	e.invalidateIPv6Routes()
	if !e.restoreDegraded("nwg2") {
		t.Fatal("both sides without v6: restore must complete as a last chance")
	}
	if got := mt.group("g1").Interface; got != "nwg2" {
		t.Fatalf("group was not returned to the original when no side had v6: %q", got)
	}
	if _, ok := st.Store.DegradedGroups()["g1"]; ok {
		t.Fatal("degraded flag was not cleared after the last-chance restore")
	}
}

func TestSuspendGroupsLastChanceOnV4OnlyPolicyBackup(t *testing.T) {
	// запасной интерфейс без v6: раньше группа оставалась на мёртвом
	// основном и умирала целиком, теперь перевод выполняется последним
	// шансом (слово владельца 17.12.2026)
	mt, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "nwg2", Enable: true,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	policy := store.GroupPolicy{OnDead: store.PolicyIface, Iface: "tun9"}
	if err := st.SetGroupPolicy("g1", &policy); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev nwg2")
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	e := newEngine(st.Store, fb, cl, mtURL)
	e.checkPool("proton")

	e.suspendGroups(st.Store.Pools()[0])
	if got := mt.group("g1").Interface; got != "tun9" {
		t.Fatalf("v4-only backup must be used as a last chance: interface=%q", got)
	}
	if !mt.group("g1").Enable {
		t.Fatal("last-chance switch must keep the group enabled")
	}
	dg, ok := st.Store.DegradedGroups()["g1"]
	if !ok || dg.OrigIface != "nwg2" {
		t.Fatalf("degraded flag missing or wrong: %+v (ok=%v)", dg, ok)
	}
}

func TestIPv6ProbeStatusKeepsStaleVerdict(t *testing.T) {
	// TTL пробы истёк, новой нет: статус держит вердикт последней пробы,
	// а не not_checked - иначе чип привязки мигает зелёным в паузах
	// между пробами (живая проверка 17.12)
	_, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "nwg2", Enable: true,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	policy := store.GroupPolicy{OnDead: store.PolicyIface, Iface: "tun9"}
	if err := st.SetGroupPolicy("g1", &policy); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetIfaceProbeV6("tun9", &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2001:4860:4860::8844"}); err != nil {
		t.Fatal(err)
	}
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	fb.TunnelsOverride = []platform.SlotInfo{{Device: "tun9", LinkUp: true}}
	fb.DeviceProbe["tun9"] = fake.DevProbe{OK: true, RTTms: 40}
	e := newEngine(st.Store, fb, cl, mtURL)
	e.refreshProbeStatus("tun9")
	waitForIPv6Status(t, e, "tun9", IPv6StatusOK)

	// сеть не менялась, пробу никто не перезапускал, TTL вышел
	cl.Add(probeStatusTTL + time.Second)
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusOK {
		t.Fatalf("stale verdict lost after TTL: %q", got)
	}

	// проба перезапустилась (перепроверка идёт) - вердикт предыдущей;
	// фейковая проба мгновенная, ждём и новый вердикт
	fb.DeviceProbe["tun9"] = fake.DevProbe{OK: false}
	e.refreshProbeStatus("tun9")
	deadline := time.Now().Add(2 * time.Second)
	for e.DeviceIPv6Status("tun9") != IPv6StatusUnreachable && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.DeviceIPv6Status("tun9"); got != IPv6StatusUnreachable {
		t.Fatalf("new probe result did not arrive: %q", got)
	}
}

// флаг degraded с исчезнувшим исходником навсегда блокировал политику
// группы (прод-кейс 18.12: флаг на мёртвый awgfree) - watchdog снимает
// его после N циклов и пишет событие
func TestClearStaleDegradedDropsMissingIface(t *testing.T) {
	_, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "x", Interface: "tun9", Enable: true,
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	st.Store.MutateDegraded(func(m map[string]store.DegradedGroup) {
		m["g1"] = store.DegradedGroup{OrigIface: "nwg9-мертвый", Mode: store.PolicyIface}
	})
	e := newEngine(st.Store, fb, cl, mtURL)
	for i := 0; i < degStaleCycles; i++ {
		e.clearStaleDegraded()
	}
	if _, ok := st.Store.DegradedGroups()["g1"]; ok {
		t.Fatal("флаг на несуществующий интерфейс не сброшен")
	}
}

// живой исходник флаг не сбрасывает
func TestClearStaleDegradedKeepsKnownIface(t *testing.T) {
	_, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "x", Interface: "tun9", Enable: true,
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	if err := st.SetIfaceMode("tun9", store.IfaceExternal); err != nil {
		t.Fatal(err)
	}
	st.Store.MutateDegraded(func(m map[string]store.DegradedGroup) {
		m["g1"] = store.DegradedGroup{OrigIface: "nwg2", Mode: store.PolicyIface}
	})
	e := newEngine(st.Store, fb, cl, mtURL)
	for i := 0; i < degStaleCycles+2; i++ {
		e.clearStaleDegraded()
	}
	if _, ok := st.Store.DegradedGroups()["g1"]; !ok {
		t.Fatal("флаг с живым исходником сброшен зря")
	}
}
