package machine

import (
	"path/filepath"
	"strconv"
)

// BuildArgs is the sax-machine command line that runs machine dir as a
// container-machine daemon.
func BuildArgs(c Config, a Assets, dir, home string) []string {
	if goos == "windows" {
		return wslBuildArgs(a, dir)
	}
	args := []string{
		"-cm", "-daemon", "-state", dir,
		"-kernel", a.Kernel, "-initrd", a.Initrd, "-image", a.Image,
		"-data", filepath.Join(dir, dataDisk), "-data-size", strconv.FormatInt(c.DiskGiB, 10),
		"-cpus", strconv.FormatUint(uint64(c.CPUs), 10), "-mem", strconv.FormatUint(c.MemMiB, 10),
	}
	if c.ShareHome && home != "" {
		args = append(args, "-ws", home)
	}
	return args
}
