//go:build linux && 386

package relay

import (
	"syscall"
	"unsafe"
)

// socketcallGetsockopt - номер socketcall-вызова getsockopt (386:
// системные вызовы сети идут через socketcall(102, номер, аргументы)).
const socketcallGetsockopt = 15

// getsockoptOrigDst - getsockopt(SOL_IP, SO_ORIGINAL_DST) на 386:
// через socketcall, прямого SYS_GETSOCKOPT в нумерации 386 нет.
func getsockoptOrigDst(fd int, sa unsafe.Pointer, size *uintptr) error {
	_, _, e := syscall.Syscall6(syscall.SYS_SOCKETCALL, socketcallGetsockopt, uintptr(fd), solIP, soOriginalDst,
		uintptr(sa), uintptr(unsafe.Pointer(size)))
	// e != 0, а не return e: Errno(0) в error-интерфейсе - НЕ nil
	// (см. getsockopt_linux.go).
	if e != 0 {
		return e
	}
	return nil
}