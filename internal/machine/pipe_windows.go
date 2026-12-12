//go:build windows

package machine

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procWaitNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW")

// pipeExists reports whether the named pipe exists, without connecting
// (a connection would make the helper start a relay).
func pipeExists(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	r, _, err := procWaitNamedPipe.Call(uintptr(unsafe.Pointer(p)), 1)
	// busy (every instance taken, ERROR_SEM_TIMEOUT) is there too
	return r != 0 || errors.Is(err, windows.ERROR_SEM_TIMEOUT)
}
