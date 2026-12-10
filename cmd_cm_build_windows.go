package main

import (
	"os/exec"
	"syscall"
)

func ownProcessGroup() *syscall.SysProcAttr { return nil }

func exitStatus(exit *exec.ExitError) int { return exit.ExitCode() }
