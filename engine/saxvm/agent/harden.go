//go:build linux

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	securejoin "github.com/cyphar/filepath-securejoin"
	"golang.org/x/sys/unix"
)

// maskPaths hides each path in root as runc does: a directory under an
// empty read-only tmpfs, anything else under /dev/null. Missing paths are
// skipped.
func maskPaths(root string, paths []string, devNull string) error {
	for _, p := range paths {
		dest, err := securejoin.SecureJoin(root, p)
		if err != nil {
			return err
		}
		fi, err := os.Lstat(dest)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("mask %s: %w", p, err)
		}
		if fi.IsDir() {
			err = unix.Mount("tmpfs", dest, "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=0,mode=0555")
		} else {
			err = unix.Mount(devNull, dest, "", unix.MS_BIND, "")
		}
		if err != nil {
			return fmt.Errorf("mask %s: %w", p, err)
		}
	}
	return nil
}

// readonlyPaths makes each path in root read-only (with its submounts).
func readonlyPaths(root string, paths []string) error {
	for _, p := range paths {
		dest, err := securejoin.SecureJoin(root, p)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(dest); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := unix.Mount(dest, dest, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return fmt.Errorf("read-only %s: %w", p, err)
		}
		err = unix.MountSetattr(-1, dest, unix.AT_RECURSIVE|unix.AT_SYMLINK_NOFOLLOW, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY})
		if errors.Is(err, unix.ENOSYS) {
			err = remountReadonly(dest)
		}
		if err != nil {
			return fmt.Errorf("read-only %s: %w", p, err)
		}
	}
	return nil
}

// remountReadonly makes a bind read-only on kernels without
// mount_setattr, keeping its nosuid, nodev and noexec (a bind remount
// replaces the flags).
func remountReadonly(dest string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dest, &st); err != nil {
		return err
	}
	flags := uintptr(unix.MS_BIND | unix.MS_REMOUNT | unix.MS_RDONLY)
	for _, f := range [][2]int64{{unix.ST_NOSUID, unix.MS_NOSUID}, {unix.ST_NODEV, unix.MS_NODEV}, {unix.ST_NOEXEC, unix.MS_NOEXEC}} {
		if st.Flags&f[0] != 0 {
			flags |= uintptr(f[1])
		}
	}
	return unix.Mount("", dest, "", flags, "")
}

// newRootDir is where the container's root waits while the share is
// detached.
const newRootDir = "/sax-root"

// switchRoot makes root the VM's root, as switch_root does for a booted
// system: the shared directory is detached, the initramfs emptied, and the
// agent's own mounts left unreachable. A process that escapes a chroot
// lands in the empty initramfs, not in the share or the agent's files.
//
// It returns where the VM's own sysfs stays reachable for the agent (the
// container's /sys is usually read-only).
func switchRoot(root string) (sys string, err error) {
	if err := os.MkdirAll(newRootDir, 0o700); err != nil {
		return "", err
	}
	if err := unix.Mount(root, newRootDir, "", unix.MS_MOVE, ""); err != nil {
		return "", fmt.Errorf("move the root: %w", err)
	}
	if err := unix.Unmount(shareDir, unix.MNT_DETACH); err != nil {
		return "", fmt.Errorf("detach the share: %w", err)
	}
	sysFd, err := unix.Open("/sys", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("keep sysfs: %w", err)
	}
	if err := emptyInitramfs("/"); err != nil {
		return "", err
	}
	for _, m := range []string{"/run", "/dev", "/sys", "/proc"} {
		_ = unix.Unmount(m, unix.MNT_DETACH)
	}
	if err := unix.Chdir(newRootDir); err != nil {
		return "", err
	}
	if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return "", fmt.Errorf("switch root: %w", err)
	}
	if err := unix.Chroot("."); err != nil {
		return "", fmt.Errorf("switch root: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return "", err
	}
	return "/proc/self/fd/" + strconv.Itoa(sysFd), nil
}

// emptyInitramfs removes the initramfs's files (the agent, which runs
// from memory, among them), never crossing into a mount.
func emptyInitramfs(dir string) error {
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return err
	}
	return removeOnDevice(dir, st.Dev, true)
}

func removeOnDevice(p string, dev uint64, top bool) error {
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		return err
	}
	if st.Dev != dev {
		return nil // a mount point: leave it
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		entries, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := removeOnDevice(filepath.Join(p, e.Name()), dev, false); err != nil {
				return err
			}
		}
		if top {
			return nil
		}
	}
	if err := unix.Unlinkat(unix.AT_FDCWD, p, removeFlags(st.Mode)); err != nil && !errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("remove %s: %w", p, err)
	}
	return nil
}

func removeFlags(mode uint32) int {
	if mode&unix.S_IFMT == unix.S_IFDIR {
		return unix.AT_REMOVEDIR
	}
	return 0
}
