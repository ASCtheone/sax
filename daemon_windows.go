//go:build windows && !sax_core && !sax_cm && !sax_vm

package main

import (
	"os/exec"
	"syscall"
)

func setWindowsProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x00000008, // DETACHED_PROCESS
	}
}

func setUnixProcAttr(_ *exec.Cmd) {
	// no-op on Windows
}
