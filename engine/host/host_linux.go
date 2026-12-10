//go:build linux

package host

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/api"
)

func platformFacts(f api.HostFacts) api.HostFacts {
	var u unix.Utsname
	if err := unix.Uname(&u); err == nil {
		f.KernelVersion = unix.ByteSliceToString(u.Release[:])
		f.Arch = unix.ByteSliceToString(u.Machine[:])
	}
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err == nil {
		f.MemTotal = int64(si.Totalram) * int64(si.Unit)
	}
	f.CgroupVersion = "1"
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err == nil {
		f.CgroupVersion = "2"
	}
	return f
}
