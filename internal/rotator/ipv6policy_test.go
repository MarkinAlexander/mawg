package rotator

import (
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
	e.checkGroupPolicies()
	if got := mt.group("g1").Interface; got != "tun9" {
		t.Fatalf("IPv6 group should move to a route-capable, probed backup: interface=%q", got)
	}
	if got := st.State("proton").Rotations; got != rotations {
		t.Fatalf("group-specific IPv6 failure rotated the whole pool: %d -> %d", rotations, got)
	}
}

func TestRestoreDisabledIPv6GroupWaitsForRouteAndProbe(t *testing.T) {
	mt, mtURL := newGroupsMT(t, magitrickle.Group{
		ID: "g1", Name: "ipv6", Interface: "nwg2", Enable: false,
		IpOverride: &magitrickle.GroupOverride{Enabled: true, Rules: []magitrickle.OverrideRule{{
			Sources: []string{"149.154.175.100/32"}, Target: "2001:4860:4860::8888",
		}}},
	})
	st, fb, cl := setup(t, store.FallbackDirect)
	p := st.Store.Pools()[0]
	p.Settings.ProbeV6 = &store.ProbeConfig{Type: store.ProbeTypeICMP, Target: "2001:4860:4860::8844"}
	if err := st.Store.UpdatePool(p.Name, p.Settings); err != nil {
		t.Fatal(err)
	}
	st.Store.MutateState(p.Name, func(state *store.PoolState) {
		state.DisabledGroups = []string{"g1"}
	})
	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev tun9")
	e := newEngine(st.Store, fb, cl, mtURL)

	if e.restoreGroups(p, st.Store.State(p.Name)) {
		t.Fatal("restore must stay pending while the pool has no IPv6 route to the group target")
	}
	if mt.group("g1").Enable {
		t.Fatal("IPv6 group was enabled before its route was restored")
	}
	if got := st.Store.State(p.Name).DisabledGroups; len(got) != 1 || got[0] != "g1" {
		t.Fatalf("disabled group state must remain pending, got %v", got)
	}

	fb.IPv6RoutesOverride = platform.ParseIPv6Routes("2001:4860::/32 dev nwg2")
	fb.DeviceProbe["nwg2"] = fake.DevProbe{OK: true, RTTms: 20}
	e.invalidateIPv6Routes()
	e.refreshPoolProbeV6(p)
	deadline := time.Now().Add(2 * time.Second)
	for e.ipv6GroupStatus("nwg2", mt.group("g1")) != IPv6StatusOK && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.ipv6GroupStatus("nwg2", mt.group("g1")); got != IPv6StatusOK {
		t.Fatalf("IPv6 status did not become %q; got %q", IPv6StatusOK, got)
	}
	if !e.restoreGroups(p, st.Store.State(p.Name)) {
		t.Fatal("restore should complete after the pool has working IPv6")
	}
	if !mt.group("g1").Enable {
		t.Fatal("group was not enabled after IPv6 recovered")
	}
	if got := st.Store.State(p.Name).DisabledGroups; len(got) != 0 {
		t.Fatalf("disabled group state was not cleared after restore: %v", got)
	}
}
