package platform

import (
	"os"
	"strconv"
	"strings"
)

// LinkUpFlag - поднят ли интерфейс админом: бит IFF_UP (0x1) из
// /sys/class/net/<dev>/flags. Hex-значение вроде 0x91 (UP|NOARP|
// POINTOPOINT) нельзя сравнивать префиксом - у 0x90 (опущенный wg)
// префикс тот же "0x9"; смотрим именно младший бит. Нет /sys (не
// линукс) - false; operstate виртуальных устройств (wg/tun/ppp) -
// UNKNOWN даже у возящего трафик туннеля, поэтому не годится.
func LinkUpFlag(device string) bool {
	flags, err := os.ReadFile("/sys/class/net/" + device + "/flags")
	if err != nil {
		return false
	}
	t := strings.TrimSpace(string(flags))
	t = strings.TrimPrefix(strings.TrimPrefix(t, "0x"), "0X")
	v, err := strconv.ParseUint(t, 16, 32)
	return err == nil && v&1 == 1
}
