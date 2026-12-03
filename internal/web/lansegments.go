package web

// Локальные IPv4-подсети роутера для галочек «кто ходит в группу»:
// гостевой сегмент Кинетика (10.1.30.0/24 и т.п.) одним хостом не
// перечислить, а подсетью он легален на rev23+ (см. mtSetPolicy).
// Источник - платформенный SubnetLister; фолбэк - ядро: оно знает все
// подсети, включая гостевые мосты, без привязки к NDM/uci.

import (
	"net"
	"net/http"
	"regexp"
	"sort"

	"mawg/internal/cascade"
	"mawg/internal/platform"
)

// tunDevRe - туннельные устройства (пулы, движки, чужие VPN) не сегменты
// локалки; тот же класс имён, что у SysTunnels бэкендов.
var tunDevRe = regexp.MustCompile(`^(tun|tap|wg|awg|nwg)[0-9]+$`)

func (s *Server) lanSegments(w http.ResponseWriter, r *http.Request) {
	var segs []platform.LocalSubnet
	if sl, ok := s.backend.(platform.SubnetLister); ok {
		if out, err := sl.LocalSubnets(); err == nil && len(out) > 0 {
			segs = out
		}
	}
	if len(segs) == 0 {
		segs = kernelSubnets()
	}
	if segs == nil {
		segs = []platform.LocalSubnet{}
	}
	// стабильный порядок независимо от источника (map у бэкендов)
	sort.Slice(segs, func(i, j int) bool { return segs[i].CIDR < segs[j].CIDR })
	writeJSON(w, http.StatusOK, map[string]any{
		"segments":    segs,
		"routerAddrs": cascade.RouterAddrs(),
	})
}

// kernelSubnets - фолбэк без платформенного листера (dev на ПК, сбой
// RCI/uci): один сегмент на интерфейс; /32 (ppp-адреса) и туннельные
// имена не сегменты.
func kernelSubnets() []platform.LocalSubnet {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []platform.LocalSubnet
	for _, ifc := range ifaces {
		if tunDevRe.MatchString(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ones, bits := ipn.Mask.Size()
			if bits != 32 || ones >= 32 || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			v4 := net.IPNet{IP: ipn.IP.To4().Mask(ipn.Mask), Mask: ipn.Mask}
			out = append(out, platform.LocalSubnet{CIDR: v4.String(), Iface: ifc.Name})
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CIDR < out[j].CIDR })
	return out
}
