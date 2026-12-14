//go:build linux

// Command init is the spike's PID 1: it mounts the container's root from
// virtio-fs, runs one command in it, prints the exit code and the guest's
// uptime at each step on the console, then powers the VM off.
package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

func uptime() string {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return "?"
	}
	return strings.Fields(string(b))[0]
}

func must(what string, err error) {
	if err != nil {
		fmt.Printf("saxvm: %s: %v\n", what, err)
		off()
	}
}

func off() {
	syscall.Sync()
	_ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
	select {}
}

// cmdline returns the value of key=... on the kernel command line.
func cmdline(key string) string {
	b, _ := os.ReadFile("/proc/cmdline")
	for _, f := range strings.Fields(string(b)) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return ""
}

func main() {
	must("mkdir", os.MkdirAll("/proc", 0o555))
	must("proc", syscall.Mount("proc", "/proc", "proc", 0, ""))
	fmt.Printf("saxvm: init at %ss\n", uptime())
	_ = os.MkdirAll("/r", 0o755)
	must("virtiofs", syscall.Mount("rootfs", "/r", "virtiofs", 0, ""))
	for _, m := range [][3]string{{"proc", "/r/proc", "proc"}, {"sysfs", "/r/sys", "sysfs"}, {"devtmpfs", "/r/dev", "devtmpfs"}} {
		_ = os.MkdirAll(m[1], 0o755)
		must(m[1], syscall.Mount(m[0], m[1], m[2], 0, ""))
	}
	fmt.Printf("saxvm: mounted at %ss\n", uptime())
	args := strings.Split(cmdline("sax.cmd"), ",")
	if args[0] == "" {
		args = []string{"/bin/true"}
	}
	pid, err := syscall.ForkExec(args[0], args, &syscall.ProcAttr{
		Env:   []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		Files: []uintptr{0, 1, 2},
		Sys:   &syscall.SysProcAttr{Chroot: "/r"},
	})
	must("exec "+args[0], err)
	var ws syscall.WaitStatus
	_, err = syscall.Wait4(pid, &ws, 0, nil)
	must("wait", err)
	fmt.Printf("saxvm: exit=%d at %ss\n", ws.ExitStatus(), uptime())
	off()
}
