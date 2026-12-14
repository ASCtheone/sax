//go:build linux

package seccomp

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Install loads f for the calling thread (lock it: exec keeps the caller's
// filter). It needs no_new_privs, or CAP_SYS_ADMIN.
func (f *Filter) Install() error {
	if len(f.Program) == 0 {
		return nil
	}
	prog := make([]unix.SockFilter, len(f.Program))
	for i, r := range f.Program {
		prog[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, uintptr(f.Flags), uintptr(unsafe.Pointer(&fprog)))
	if errno != 0 {
		return fmt.Errorf("seccomp: %w", errno)
	}
	return nil
}
