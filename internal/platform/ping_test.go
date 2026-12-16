package platform

import "testing"

func TestPingArgsSelectsIPv6(t *testing.T) {
	if got := PingArgs("nwg2", "2001:4860:4860::8888"); len(got) != 8 || got[0] != "-6" {
		t.Fatalf("IPv6 ping args = %v", got)
	}
	if got := PingArgs("nwg2", "1.1.1.1"); len(got) != 7 || got[0] == "-6" {
		t.Fatalf("IPv4 ping args = %v", got)
	}
}
