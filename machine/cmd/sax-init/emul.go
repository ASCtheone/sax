//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/asc/sax/machine/binfmt"
)

const (
	binfmtMount = "/proc/sys/fs/binfmt_misc"
	rosettaTag  = "rosetta" // the virtio-fs share sax-machine adds
	rosettaDir  = "/run/rosetta"
)

// setupEmulation lets the arm64 guest run other architectures' binaries
// (docker run --platform linux/amd64, multi-platform builds): Rosetta for
// x86-64 when the Mac shares it (sax.rosetta=1), QEMU for the rest. It
// runs before containerd and buildkitd, which look for emulators at start.
func setupEmulation() error {
	if !cmEnabled() && cmdlineValue("sax.docker") != "1" {
		return nil
	}
	if err := mountBinfmt(); err != nil {
		return err
	}
	// Rosetta first, on its own: x86-64 goes to QEMU unless it is
	// really registered (the share can mount without a usable binary).
	var done []binfmt.Emulator
	var errs []error
	if cmdlineValue("sax.rosetta") == "1" {
		if err := mountRosetta(); err != nil {
			errs = append(errs, err)
		} else {
			d, err := binfmt.Register(binfmtMount, []binfmt.Emulator{binfmt.Rosetta(rosettaDir)})
			done, errs = append(done, d...), append(errs, err)
		}
	}
	d, err := binfmt.Register(binfmtMount, binfmt.QEMUFor(runtime.GOARCH, imageBinDir, len(done) == 0))
	done, errs = append(done, d...), append(errs, err)
	names := make([]string, 0, len(done))
	for _, e := range done {
		names = append(names, e.Arch+"="+e.Name)
	}
	logf("emulation: %s", strings.Join(names, " "))
	return errors.Join(errs...)
}

func mountBinfmt() error {
	if _, err := os.Stat(binfmtMount + "/register"); err == nil {
		return nil
	}
	if err := unix.Mount("binfmt_misc", binfmtMount, "binfmt_misc", 0, ""); err != nil {
		return fmt.Errorf("mount binfmt_misc: %w", err)
	}
	return nil
}

func mountRosetta() error {
	if err := os.MkdirAll(rosettaDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", rosettaDir, err)
	}
	if err := unix.Mount(rosettaTag, rosettaDir, "virtiofs", unix.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("mount the rosetta share: %w", err)
	}
	return nil
}
