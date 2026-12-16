package platform

import "testing"

func TestIPv6RouteSnapshotMatchesDeviceAndPrefix(t *testing.T) {
	routes := ParseIPv6Routes(`
2001:4860::/32 dev nwg2 table 51820 proto static
2001:db8:abcd::/48 dev nwg3 proto static
ff00::/8 dev nwg2 proto static
unreachable default dev nwg4
`)
	if !HasIPv6Route(routes, "nwg2") {
		t.Fatal("nwg2 should have a usable IPv6 route")
	}
	if !HasIPv6RouteTo(routes, "nwg2", "2001:4860:4860::8888") {
		t.Fatal("matching destination prefix should be routable via nwg2")
	}
	if HasIPv6RouteTo(routes, "nwg2", "2001:4861::8888") {
		t.Fatal("destination outside AllowedIPs-derived prefix must not match")
	}
	if HasIPv6RouteTo(routes, "nwg3", "2001:4860:4860::8888") {
		t.Fatal("routes on another device must not match")
	}
	if HasIPv6Route(routes, "nwg4") {
		t.Fatal("unreachable routes must not count as IPv6 configuration")
	}
}
