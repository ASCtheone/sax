package updater

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// The commands that update sax installed from the deb or rpm package.
const (
	DebUpgradeCommand = "sudo apt-get install --only-upgrade sax"
	RpmUpgradeCommand = "sudo dnf upgrade sax"
)

// linuxPkgBin is where the deb and rpm packages install sax.
const linuxPkgBin = "/usr/bin/sax"

// LinuxPkgHint is the command that updates the running sax when a deb or
// rpm package installed it, else "".
func LinuxPkgHint() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return linuxPkgHint(exe, "/var/lib/dpkg/info", rpmOwns)
}

func linuxPkgHint(exe, dpkgInfo string, rpmOwns func(string) bool) string {
	if exe != linuxPkgBin {
		return ""
	}
	if dpkgLists(filepath.Join(dpkgInfo, "sax.list"), linuxPkgBin) {
		return DebUpgradeCommand
	}
	if rpmOwns(linuxPkgBin) {
		return RpmUpgradeCommand
	}
	return ""
}

// dpkgLists reports whether dpkg's file list for a package holds path.
func dpkgLists(list, path string) bool {
	f, err := os.Open(list)
	if err != nil {
		return false
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if s.Text() == path {
			return true
		}
	}
	return false
}

// rpmOwns reports whether the rpm package sax owns path.
func rpmOwns(path string) bool {
	if _, err := exec.LookPath("rpm"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "rpm", "-qf", "--qf", "%{NAME}", path).Output()
	return err == nil && string(out) == "sax"
}

// ManagedHint is how to update sax when a package manager installed it
// (Homebrew, deb or rpm), else "": then sax updates itself. The Mac pkg
// updates itself, by installing the new pkg (see PkgInstaller).
func ManagedHint() string {
	if HomebrewManaged() {
		return HomebrewUpgradeCommand
	}
	return LinuxPkgHint()
}
