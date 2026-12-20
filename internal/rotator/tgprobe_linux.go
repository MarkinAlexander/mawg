//go:build linux

package rotator

import (
	"context"
	"net"
)

// mtprotoDeviceDialer - TCP через заданный интерфейс (SO_BINDTODEVICE), как
// httpProbe: иначе роутерский сокет уйдёт по основной таблице мимо туннеля.
func mtprotoDeviceDialer() mtprotoDialer {
	return func(ctx context.Context, device, addr string) (net.Conn, error) {
		d := &net.Dialer{Timeout: mtprotoTimeout, Control: bindToDevice(device)}
		return d.DialContext(ctx, "tcp", addr)
	}
}

const mtprotoSupported = true
