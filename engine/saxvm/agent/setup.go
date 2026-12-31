//go:build linux

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/asc/sax/engine/saxvm/proto"
	securejoin "github.com/cyphar/filepath-securejoin"
	"golang.org/x/sys/unix"
)

// bindFlagMask are the flags a read-only or restricted bind is remounted with.
const bindFlagMask = unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC

// optionalTypes may be missing from the guest kernel; the container starts
// without them.
var optionalTypes = map[string]bool{"mqueue": true, "cgroup": true, "cgroup2": true}

// devLinks are what runc puts in a container's /dev besides the nodes.
var devLinks = [][2]string{
	{"/proc/self/fd", "fd"}, {"/proc/self/fd/0", "stdin"}, {"/proc/self/fd/1", "stdout"},
	{"/proc/self/fd/2", "stderr"}, {"/proc/kcore", "core"}, {"pts/ptmx", "ptmx"},
}

// setupRoot makes root (inside share) the container's root as s describes.
func setupRoot(share, root string, s proto.Setup) error {
	if err := s.Validate(); err != nil {
		return err
	}
	// a mount point of its own, so a read-only root affects only it
	if err := unix.Mount(root, root, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind root: %w", err)
	}
	for _, m := range s.Mounts {
		if err := mountOne(share, root, m); err != nil {
			return fmt.Errorf("mount %s: %w", m.Dest, err)
		}
	}
	if s.Readonly {
		if err := unix.Mount("", root, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
			return fmt.Errorf("read-only root: %w", err)
		}
	}
	if s.Hostname != "" {
		if err := unix.Sethostname([]byte(s.Hostname)); err != nil {
			return fmt.Errorf("hostname: %w", err)
		}
	}
	return nil
}

func mountOne(share, root string, m proto.Mount) error {
	dest, err := securejoin.SecureJoin(root, m.Dest)
	if err != nil {
		return err
	}
	if m.Bind {
		return bindOne(filepath.Join(share, m.Source), dest, m.Options)
	}
	flags, data := parseOptions(m.Options)
	typ, src := m.Type, m.Source
	switch {
	case typ == "tmpfs" && m.Dest == "/dev":
		// the VM's own devices: only what the guest kernel has
		typ, src, data = "devtmpfs", "devtmpfs", ""
	case typ == "cgroup":
		typ, src, data = "cgroup2", "cgroup2", ""
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	// read-only as a mount, never as a filesystem: sysfs, proc and
	// cgroup2 share one superblock in the VM, and a read-only mount of
	// one made the agent's own cgroups (a pod VM's members) read-only
	flags, ro := mountFlags(flags)
	if err := unix.Mount(src, dest, typ, flags, data); err != nil {
		if optionalTypes[m.Type] && (errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOENT)) {
			logf("skipping %s at %s: %v", m.Type, m.Dest, err)
			return nil
		}
		return err
	}
	if ro {
		if err := unix.Mount("", dest, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|(flags&bindFlagMask), ""); err != nil {
			return fmt.Errorf("read-only %s: %w", m.Dest, err)
		}
	}
	if typ == "devtmpfs" {
		return devSymlinks(dest)
	}
	return nil
}

// mountFlags are a mount's flags without MS_RDONLY, and whether it was
// asked for: the mount is made read-only by a remount of its own.
func mountFlags(flags uintptr) (uintptr, bool) {
	return flags &^ unix.MS_RDONLY, flags&unix.MS_RDONLY != 0
}

func bindOne(src, dest string, opts []string) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		err = os.MkdirAll(dest, 0o755)
	} else {
		err = mkfile(dest)
	}
	if err != nil {
		return err
	}
	if err := unix.Mount(src, dest, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return err
	}
	flags, _ := parseOptions(opts)
	if flags&bindFlagMask == 0 {
		return nil
	}
	return unix.Mount("", dest, "", unix.MS_BIND|unix.MS_REMOUNT|(flags&bindFlagMask), "")
}

func mkfile(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

func devSymlinks(dev string) error {
	for _, l := range devLinks {
		p := filepath.Join(dev, l[1])
		_ = os.Remove(p)
		if err := os.Symlink(l[0], p); err != nil {
			return err
		}
	}
	return nil
}
