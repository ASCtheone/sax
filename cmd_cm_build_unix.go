//go:build !windows && !sax_core && !sax_term && !sax_vm

package main

import (
	"os/exec"
	"syscall"
)

func ownProcessGroup() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// exitStatus is the helper's exit code, or 128+n when signal n killed it,
// as a shell reports it.
func exitStatus(exit *exec.ExitError) int {
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return exit.ExitCode()
}
