//go:build linux && !386

package relay

import (
	"syscall"
	"unsafe"
)

// getsockoptOrigDst - getsockopt(SOL_IP, SO_ORIGINAL_DST) прямым
// системным вызовом (номер SYS_GETSOCKOPT есть во всех арх, кроме 386 -
// там getsockopt ходит через socketcall, см. getsockopt_386.go).
func getsockoptOrigDst(fd int, sa unsafe.Pointer, size *uintptr) error {
	_, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), solIP, soOriginalDst,
		uintptr(sa), uintptr(unsafe.Pointer(size)), 0)
	// e != 0, а не return e: Errno(0) в error-интерфейсе - НЕ nil
	// (классическая ловушка Go): прямой возврат делал успешный
	// getsockopt ошибкой «errno 0» на всех платформах (выявлено
	// live-тестом на OpenWrt; юнит-тесты инъектируют lookupDst).
	if e != 0 {
		return e
	}
	return nil
}