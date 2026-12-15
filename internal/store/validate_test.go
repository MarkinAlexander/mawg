package store

import "testing"

func TestValidProbeHost(t *testing.T) {
	valid := []string{"1.1.1.1", "8.8.8.8", "192.0.2.10", "162.159.193.10"}
	for _, h := range valid {
		if !ValidProbeHost(h) {
			t.Fatalf("%s must be valid", h)
		}
	}
	invalid := []string{
		"", "localhost", "192.168.0.1", "10.2.0.1", "172.16.0.1", "127.0.0.1",
		"169.254.1.1", "0.0.0.0", "255.255.255.255", "224.0.0.1", "2001:db8::1",
	}
	for _, h := range invalid {
		if ValidProbeHost(h) {
			t.Fatalf("%s must be invalid", h)
		}
	}
}

func TestCreatePoolRejectsBadProbe(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("p", PoolSettings{ProbeHost: "192.168.0.5"}); err == nil {
		t.Fatal("private probe host must be rejected")
	}
	if err := st.UpdatePool("p", PoolSettings{ProbeHost: "10.0.0.1"}); err == nil {
		t.Fatal("update with private probe host must be rejected")
	}
}

func TestValidProbeTargetAllowsPublicIPv6(t *testing.T) {
	for _, target := range []string{"2001:4860:4860::8888", "2606:4700:4700::1111"} {
		if !ValidProbeTarget(target) {
			t.Fatalf("%s must be valid", target)
		}
	}
	for _, target := range []string{"::1", "fe80::1", "fd00::1"} {
		if ValidProbeTarget(target) {
			t.Fatalf("%s must be invalid", target)
		}
	}
}

func TestValidIPv6ProbeTargetRequiresPublicIPv6Literal(t *testing.T) {
	if !ValidIPv6ProbeTarget("2606:4700:4700::1111") {
		t.Fatal("public IPv6 literal must be valid")
	}
	for _, target := range []string{"", "1.1.1.1", "https://example.com", "::1", "fe80::1", "fd00::1", "2001:db8::1", "::ffff:8.8.8.8"} {
		if ValidIPv6ProbeTarget(target) {
			t.Fatalf("%q must not be a valid public IPv6 probe target", target)
		}
	}
}

func TestCreatePoolValidatesIPv6ProbeFamily(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("bad", PoolSettings{ProbeV6: &ProbeConfig{Type: ProbeTypeICMP, Target: "1.1.1.1"}}); err == nil {
		t.Fatal("IPv4 target must be rejected for the IPv6 probe")
	}
	if _, err := st.CreatePool("bad-type", PoolSettings{ProbeV6: &ProbeConfig{Type: ProbeTypeHTTP, Target: "2606:4700:4700::1111"}}); err == nil {
		t.Fatal("HTTP type must be rejected for the IPv6 ICMP probe")
	}
	if _, err := st.CreatePool("good", PoolSettings{ProbeV6: &ProbeConfig{Type: ProbeTypeICMP, Target: "2606:4700:4700::1111"}}); err != nil {
		t.Fatalf("valid IPv6 probe target rejected: %v", err)
	}
	p, ok := st.Pool("good")
	if !ok || p.Settings.ProbeV6 == nil || p.Settings.ProbeV6.Target != "2606:4700:4700::1111" {
		t.Fatalf("IPv6 probe configuration was not retained: %+v", p.Settings.ProbeV6)
	}
}
