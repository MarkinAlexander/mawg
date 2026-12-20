package main

import (
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"

	"mawg/internal/rotator"
)

// tgProbeAddr - адрес без порта получает 443; v6 в скобках.
func tgProbeAddr(a string) string {
	if strings.Contains(a, "]") || strings.Count(a, ":") == 1 {
		return a
	}
	if ip, err := netip.ParseAddr(a); err == nil && ip.Is6() {
		return net.JoinHostPort(a, "443")
	}
	return a + ":443"
}

const tgProbeUsage = "использование: mawg tg-probe <интерфейс[,интерфейс...]> [адрес[:порт]...]\n" +
	"  без адресов - все известные адреса DC Telegram (порт 443)"

// cmdTGProbe - ручная матрица (адрес DC, туннель): живость MTProto нельзя
// увидеть обычными пробами (инцидент 18.12.2026).
func cmdTGProbe(args []string) int {
	if len(args) == 0 {
		fmt.Println(tgProbeUsage)
		return 2
	}
	devices := strings.Split(args[0], ",")
	var addrs []string
	if len(args) > 1 {
		for _, a := range args[1:] {
			addrs = append(addrs, tgProbeAddr(a))
		}
	} else {
		for _, dc := range rotator.TelegramDCs() {
			addrs = append(addrs, dc.Endpoints()...)
		}
	}
	results := rotator.MTProtoProbeRouted(devices, addrs)
	sort.Slice(results, func(i, j int) bool {
		if results[i].Device != results[j].Device {
			return results[i].Device < results[j].Device
		}
		return results[i].Addr < results[j].Addr
	})
	bad := 0
	for _, r := range results {
		note := r.Note
		if note == "" {
			note = r.Verdict.Text()
		}
		fmt.Printf("%-8s %-26s %-24s %5dмс  %s\n", r.Device, r.Addr, r.Verdict, r.RttMs, note)
		if r.Verdict != rotator.MTProtoAlive {
			bad++
		}
	}
	if bad > 0 {
		return 1
	}
	return 0
}
