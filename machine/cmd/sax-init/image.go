//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/asc/sax/machine/disk"
)

const (
	imageLower = "/.sax/lower" // erofs root image, read-only
	imageUpper = "/.sax/upper" // tmpfs: overlay upper + work dirs
	dataMount  = "/var/lib/sax"
)

// earlyCmdline reads one kernel cmdline value before setup() has mounted
// /proc, mounting and unmounting it around the read.
func earlyCmdline(key string) string {
	_ = os.MkdirAll("/proc", 0o755)
	if err := unix.Mount("proc", "/proc", "proc", 0, ""); err != nil {
		return ""
	}
	defer unix.Unmount("/proc", 0)
	return cmdlineValue(key)
}

// enterImage mounts the root image from dev under a tmpfs overlay, copies
// sax-init (and ss) into it, makes it the root and re-executes sax-init.
// Only returns on failure; the caller then falls back to the initramfs.
func enterImage(name string) error {
	dev, err := disk.DevPath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll("/dev", 0o755); err != nil {
		return fmt.Errorf("mkdir /dev: %w", err)
	}
	if err := unix.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""); err != nil {
		return fmt.Errorf("mount devtmpfs: %w", err)
	}
	defer unix.Unmount("/dev", unix.MNT_DETACH)
	steps := []mount{
		{dev, imageLower, "erofs", ""},
		{"tmpfs", imageUpper, "tmpfs", "mode=0755"},
	}
	for _, m := range steps {
		if err := os.MkdirAll(m.dst, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", m.dst, err)
		}
		flags := uintptr(0)
		if m.fstype == "erofs" {
			flags = unix.MS_RDONLY
		}
		if err := unix.Mount(m.src, m.dst, m.fstype, flags, m.data); err != nil {
			return fmt.Errorf("mount %s on %s: %w", m.src, m.dst, err)
		}
	}
	for _, d := range []string{imageUpper + "/upper", imageUpper + "/work", newRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s/upper,workdir=%s/work", imageLower, imageUpper, imageUpper)
	if err := unix.Mount("overlay", newRoot, "overlay", 0, opts); err != nil {
		return fmt.Errorf("mount overlay root: %w", err)
	}
	if err := carryIntoRoot(newRoot, initrdCarry); err != nil {
		return err
	}
	if err := unix.Unmount("/dev", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("unmount early /dev: %w", err)
	}
	return enterRoot(newRoot, "/sbin/sax-init")
}

// carry is a file of the initrd copied into the image's root at boot.
type carry struct {
	from, to string
	required bool
}

// initrdCarry: sax-init, and what the initrd ships for the image: the
// shell, the engine, and saxvm's shim and agent (the shim finds the agent,
// and the image's Cloud Hypervisor, virtiofsd and kernel, in
// ../libexec/sax).
var initrdCarry = []carry{
	{from: "/init", to: "/sbin/sax-init", required: true},
	{from: "/bin/ss", to: "/usr/local/bin/ss"},
	{from: engineInitrd, to: engineImage},
	{from: "/bin/containerd-shim-saxvm-v1", to: "/usr/local/bin/containerd-shim-saxvm-v1"},
	{from: "/bin/saxvm-agent", to: "/usr/local/libexec/sax/saxvm-agent"},
}

// carryIntoRoot copies files into root, creating their directories; an
// optional file that isn't there is skipped.
func carryIntoRoot(root string, files []carry) error {
	for _, f := range files {
		if _, err := os.Stat(f.from); err != nil && !f.required {
			continue
		}
		to := filepath.Join(root, f.to)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return fmt.Errorf("copy %s into image: %w", f.from, err)
		}
		if err := copyFile(f.from, to, 0o755); err != nil {
			return fmt.Errorf("copy %s into image: %w", f.from, err)
		}
	}
	return nil
}

// mountData mounts the persistent data disk (sax.data=vdX) at /var/lib/sax,
// formatting it ext4 on first use, and binds the daemon state directories
// onto it so images, snapshots and build cache survive restarts.
func mountData() error {
	name := cmdlineValue("sax.data")
	if name == "" {
		return nil
	}
	dev, err := disk.DevPath(name)
	if err != nil {
		return err
	}
	if err := formatIfBlank(dev); err != nil {
		return err
	}
	if err := os.MkdirAll(dataMount, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dataMount, err)
	}
	if err := unix.Mount(dev, dataMount, "ext4", unix.MS_NOATIME, ""); err != nil {
		return fmt.Errorf("mount %s: %w", dev, err)
	}
	for _, d := range []string{"containerd", "buildkit", "docker"} {
		src, dst := dataMount+"/"+d, "/var/lib/"+d
		for _, p := range []string{src, dst} {
			if err := os.MkdirAll(p, 0o711); err != nil {
				return fmt.Errorf("mkdir %s: %w", p, err)
			}
		}
		if err := unix.Mount(src, dst, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dst, err)
		}
	}
	logf("data disk %s mounted at %s", dev, dataMount)
	return nil
}

func formatIfBlank(dev string) error {
	f, err := os.Open(dev)
	if err != nil {
		return fmt.Errorf("open %s: %w", dev, err)
	}
	ok, err := disk.HasExt4Magic(f)
	f.Close()
	if err != nil || ok {
		return err
	}
	logf("formatting %s (first boot)", dev)
	out, err := exec.Command("mkfs.ext4", "-q", "-F", "-L", "sax-data",
		"-E", "lazy_itable_init=1,lazy_journal_init=1", dev).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mkfs.ext4 %s: %w: %s", dev, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hasDataDisk reports whether /var/lib state is persistent.
func hasDataDisk() bool { return cmdlineValue("sax.data") != "" }
