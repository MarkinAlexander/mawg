//go:build !linux

package rotator

import (
	"context"
	"errors"
	"net"
)

// MTProto-проба связывает сокет с устройством (SO_BINDTODEVICE) - только linux.
var errMTProtoUnsupported = errors.New("MTProto-проба поддерживается только на linux")

const mtprotoSupported = false

func mtprotoDeviceDialer() mtprotoDialer {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, errMTProtoUnsupported
	}
}
