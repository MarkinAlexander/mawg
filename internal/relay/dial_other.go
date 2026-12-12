//go:build !linux

package relay

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// Платформенные примитивы transparent-проксирования существуют только
// на Linux (SO_ORIGINAL_DST, SO_BINDTODEVICE). На прочих ОС пакет
// компилируется для юнит-тестов механики relay (lookupDst/dialFn
// инъектируются в Server), боевой запуск - только Linux-роутеры.

func originalDst(conn net.Conn) (netip.AddrPort, error) {
	return netip.AddrPort{}, errors.New("SO_ORIGINAL_DST доступен только на Linux")
}

func dialViaDevice(ctx context.Context, device string, target netip.AddrPort) (net.Conn, error) {
	return nil, errors.New("SO_BINDTODEVICE доступен только на Linux")
}