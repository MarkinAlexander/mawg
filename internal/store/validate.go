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
	if probe == nil {
		return true
	}
	// Слово владельца 16.12.2026: v6-проба - либо Ping IPv6 (публичный
	// глобальный адрес), либо HTTP-сайт по IPv6 (резолв только AAAA на
	// стороне пробы); v4-literal в http-цели не принимаем - такая проба
	// зелёная и без рабочего v6.
	if probe.Type == ProbeTypeHTTP || IsHTTPProbe(probe.Target) {
		u, err := url.Parse(probe.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return false
		}
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.To4() != nil {
			return false
		}
		return true
	}
	return (probe.Type == "" || probe.Type == ProbeTypeICMP) && ValidIPv6ProbeTarget(probe.Target)
}
