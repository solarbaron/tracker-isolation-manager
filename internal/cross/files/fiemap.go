package files

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

func fiemap[T any](fd int, m *T) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), 0xC020660B, uintptr(unsafe.Pointer(m))); e != 0 {
		return e
	}
	return nil
}
