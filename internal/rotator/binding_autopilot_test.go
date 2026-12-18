package rotator

// Автопилот привязки (слово владельца 19.12.2026): порядок набора -
// закон, привязка сама включается при рабочем v6 интерфейса и
// приостанавливается без него - без ручных переключений.

import (
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/platform"
	"mawg/internal/store"
)

func bindingGroup(iface string) magitrickle.Group {
	return magitrickle.Group{
		ID: "g1", Name: "telegram", Interface: iface, Enable: true,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.160.0/20"}, Target: "2001:4860:4860::8888",
		}}},
	}
}

func TestBindingAutopilotSuspendsOnBrokenV6(t *testing.T) {
	mt, mtURL := newGroupsMT(t, bindingGroup("nwg2"))
	st, fb, cl := setup(t, store.FallbackDirect)
	// маршрутов v6 нет ни на одном интерфейсе: привязка доказанно мертва
	e := newEngine(st.Store, fb, cl, mtURL)

	e.bindingAutopilot([]magitrickle.Group{mt.group("g1")})
	if mt.group("g1").IpOverride == nil || mt.group("g1").IpOverride.Enabled {
		t.Fatal("привязка не приостановлена на интерфейсе без v6")
	}
	if !st.Store.BindingSuspended()["g1"] {
		t.Fatal("флаг автоприостановки не выставлен")
	}
}

func TestBindingAutopilotResumesOnV6Return(t *testing.T) {
	// приостановленная привязка: MT выключен, флаг стоит; v6 вернулся на
	// интерфейсе - автопилот включает и снимает флаг
	grp := bindingGroup("nwg2")
	grp.IpOverride.Enabled = false
	mt, mtURL := newGroupsMT(t, grp)
	st, fb, cl := setup(t, store.FallbackDirect)
	bp, ok := st.Store.Pool("proton")
	if !ok {
		t.Fatal("нет пула proton")
	}
	bp.Settings.ProbeV6 = &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2606:4700:4700::1111"}
	if err := st.Store.UpdatePool(bp.Name, bp.Settings); err != nil {
		t.Fatal(err)
	}
	e := newEngine(st.Store, fb, cl, mtURL)
	// v6 появился на nwg2: маршрут + живой авто-target
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2606:4700:4700::/32 dev nwg2")
	fb.DeviceProbe["nwg2"] = fake.DevProbe{OK: true, RTTms: 30}
	e.invalidateIPv6Routes()
	e.refreshPoolProbeV6(bp)
	waitForIPv6Status(t, e, "nwg2", IPv6StatusOK)
	st.Store.MutateBindingSuspended("g1", true)

	e.bindingAutopilot([]magitrickle.Group{mt.group("g1")})
	got := mt.group("g1")
	if got.IpOverride == nil || !got.IpOverride.Enabled {
		t.Fatal("привязка не возобновлена при вернувшемся v6")
	}
	if st.Store.BindingSuspended()["g1"] {
		t.Fatal("флаг автоприостановки не снят")
	}
}

func TestBindingAutopilotLeavesUserDisabled(t *testing.T) {
	mt, mtURL := newGroupsMT(t, bindingGroup("nwg2"))
	st, fb, cl := setup(t, store.FallbackDirect)
	// пользователь выключил привязку в MT: enabled=false, флага нет
	mt.groups[0].IpOverride.Enabled = false
	e := newEngine(st.Store, fb, cl, mtURL)

	e.bindingAutopilot([]magitrickle.Group{mt.group("g1")})
	if mt.group("g1").IpOverride == nil || mt.group("g1").IpOverride.Enabled {
		t.Fatal("выключенная пользователем привязка включилась")
	}
	if st.Store.BindingSuspended()["g1"] {
		t.Fatal("флаг автоприостановки выставлен на пользовательское выключение")
	}
}
