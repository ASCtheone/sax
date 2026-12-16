//go:build !sax_core && !sax_term && !sax_cm

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/asc/sax/internal/modules"
)

func init() {
	builtinModules["vm"] = func(args []string) { os.Exit(doVM(args[1:], os.Stdout, os.Stderr)) }
}

const vmUsage = `usage: sax vm status    where the saxvm runtime is (short: st)
       sax vm version   this module's version (short: v)

saxvm runs containers and agent sandboxes in their own micro-VMs
(docker run --isolation vm, sax cm sandbox). On Linux the runtime is on
this host; on macOS and Windows it runs inside the machine.`

// vmRuntimeDirs are where a Linux install keeps saxvm's runtime: the
// sax-vm package's and a tarball's.
var vmRuntimeDirs = []string{"/usr/libexec/sax", "/opt/sax/vm"}

// vmRuntimeFiles are the runtime's parts besides the shim.
var vmRuntimeFiles = []string{"saxvm-agent", "cloud-hypervisor", "virtiofsd", "vmlinux"}

// doVM is the vm module: `sax vm` / sxvm.
// vmAliases are the short forms of vm's commands.
var vmAliases = map[string]string{"st": "status", "v": "version"}

func doVM(args []string, out, errOut io.Writer) int {
	args = modules.Expand(args, vmAliases)
	cmd := "status"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "status":
		return vmStatus(runtime.GOOS, vmRuntimeDirs, exec.LookPath, out)
	case "version":
		fmt.Fprintf(out, "%s %s\n", says("vm", "sax vm"), version)
		return 0
	case "-h", "--help", "help":
		fmt.Fprintln(out, helpText("vm", vmUsage))
		return 0
	}
	fmt.Fprintf(errOut, "%s: unknown command %q\n%s\n", says("vm", "sax vm"), cmd, helpText("vm", vmUsage))
	return 2
}

// vmStatus reports the saxvm runtime: on Linux its shim and files, else
// where it runs instead. It returns 1 when a Linux runtime is incomplete.
func vmStatus(goos string, dirs []string, lookPath func(string) (string, error), out io.Writer) int {
	if goos != "linux" {
		fmt.Fprintln(out, "saxvm runs inside the machine on this OS: start one with sxcm machine start")
		return 0
	}
	missing := 0
	shim, err := lookPath("containerd-shim-saxvm-v1")
	if err != nil {
		fmt.Fprintln(out, "containerd-shim-saxvm-v1  missing (not on PATH)")
		missing++
	} else {
		fmt.Fprintf(out, "containerd-shim-saxvm-v1  %s\n", shim)
	}
	for _, f := range vmRuntimeFiles {
		if p := firstFile(dirs, f); p != "" {
			fmt.Fprintf(out, "%-25s %s\n", f, p)
		} else {
			fmt.Fprintf(out, "%-25s missing\n", f)
			missing++
		}
	}
	if missing > 0 {
		fmt.Fprintln(out, "saxvm isn't fully installed: install the sax-vm package")
		return 1
	}
	return 0
}

// firstFile is the first dirs/name that exists, or "".
func firstFile(dirs []string, name string) string {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
