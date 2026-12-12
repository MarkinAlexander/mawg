//go:build linux

package relay

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	soOriginalDst = 80 // getsockopt-опция ядра: оригинальный адрес до DNAT/REDIRECT
	solIP         = 0
)

// originalDst - оригинальный адрес перенаправленного соединения
// (SO_ORIGINAL_DST по conntrack - стандартный механизм прозрачного
// проксирования, redsocks и его Go-порты). Системный вызов - в
// getsockopt_linux.go (на 386 getsockopt ходит через socketcall).
func originalDst(conn net.Conn) (netip.AddrPort, error) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return netip.AddrPort{}, errors.New("соединение не TCP")
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return netip.AddrPort{}, err
	}
	var (
		sa     syscall.RawSockaddrInet4
		getErr error
	)
	if err := raw.Control(func(fd uintptr) {
		size := uintptr(unsafe.Sizeof(sa))
		getErr = getsockoptOrigDst(int(fd), unsafe.Pointer(&sa), &size)
	}); err != nil {
		return netip.AddrPort{}, err
	}
	if getErr != nil {
		return netip.AddrPort{}, getErr
	}
	addr, ok := netip.AddrFromSlice(net.IP(sa.Addr[:]).To4())
	if !ok {
		return netip.AddrPort{}, errors.New("оригинальный адрес - не IPv4")
	}
	return netip.AddrPortFrom(addr, origDstPort(sa)), nil
}

// origDstPort - порт из sockaddr_in: ядро кладёт его в network byte
// order, а поле Go-структуры uint16 читается в host order - пересобираем
// байты обратно (endianness-независимо).
func origDstPort(sa syscall.RawSockaddrInet4) uint16 {
	b := (*[2]byte)(unsafe.Pointer(&sa.Port))
	return uint16(b[0])<<8 | uint16(b[1])
}

// dialViaDevice - исходящее TCP-соединение, привязанное к системному
// интерфейсу пула (SO_BINDTODEVICE): маршрут определяется ядром по
// привязке к устройству. Bind на выключенном интерфейсе даёт
// ENETUNREACH - fail closed, неявного выхода в WAN нет.
func dialViaDevice(ctx context.Context, device string, target netip.AddrPort) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout}
	d.Control = func(network, address string, c syscall.RawConn) error {
		var bindErr error
		if err := c.Control(func(fd uintptr) {
			bindErr = unix.BindToDevice(int(fd), device)
		}); err != nil {
			return err
		}
		return bindErr
	}
	return d.DialContext(ctx, "tcp", target.String())
}