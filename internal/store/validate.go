package store

import (
	"net"
	"net/netip"
	"net/url"
	"strings"
)

func ValidProbeHost(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	return ip.String() != "255.255.255.255"
}

func IsHTTPProbe(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}

func ValidProbeTarget(target string) bool {
	if IsHTTPProbe(target) {
		u, err := url.Parse(target)
		return err == nil && u.Host != ""
	}
	ip := net.ParseIP(target)
	if ip == nil || ip.To4() != nil {
		return ValidProbeHost(target)
	}
	return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() &&
		!ip.IsMulticast() && !ip.IsUnspecified()
}

func ValidIPv6ProbeTarget(target string) bool {
	ip, err := netip.ParseAddr(target)
	if err != nil || !ip.Is6() || ip.Is4In6() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	return !netip.MustParsePrefix("2001:db8::/32").Contains(ip)
}

func ValidIPv6ProbeConfig(probe *ProbeConfig) bool {
	return probe == nil || ((probe.Type == "" || probe.Type == ProbeTypeICMP) && ValidIPv6ProbeTarget(probe.Target))
}
