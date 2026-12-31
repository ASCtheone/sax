//go:build linux

package shim

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/containerd/containerd/v2/core/mount"
	"github.com/moby/sys/mountinfo"
	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/saxvm/plan"
	"github.com/asc/sax/engine/saxvm/proto"
)

// StateRoot holds one directory per container: sockets, logs, the shared
// directory. Short, because unix socket paths are.
const StateRoot = "/run/saxvm"

// StateDir is a container's directory under root.
func StateDir(root, ns, id string) string {
	sum := sha256.Sum256([]byte(ns + "/" + id))
	return filepath.Join(root, hex.EncodeToString(sum[:12]))
}

// hostSide is what a container holds on the host: the mounts in its shared
// directory.
//
// The guest is untrusted and virtiofsd shares the directory with it, so the
// host never acts on paths the guest could have changed: the top of the
// shared directory is read-only (sealed) before the VM starts, and cleanup
// unmounts only the mounts mountinfo lists under the path the host chose,
// without following symlinks.
type hostSide struct {
	dir   string
	share string
	undo  []func() error
}

func newHostSide(dir string) (*hostSide, error) {
	h := &hostSide{dir: dir, share: filepath.Join(dir, "share")}
	if err := os.MkdirAll(filepath.Join(h.share, proto.RootfsDir), 0o700); err != nil {
		return nil, err
	}
	return h, nil
}

// mountRootfs mounts the container's root (containerd's snapshot mounts, or
// the bundle's rootfs) at share/rootfs.
func (h *hostSide) mountRootfs(mounts []mount.Mount, bundleRoot string) error {
	target := filepath.Join(h.share, proto.RootfsDir)
	var err error
	if len(mounts) > 0 {
		err = mount.All(mounts, target)
	} else {
		err = unix.Mount(bundleRoot, target, "", unix.MS_BIND|unix.MS_REC, "")
	}
	if err != nil {
		return fmt.Errorf("mount the rootfs: %w", err)
	}
	h.undo = append(h.undo, func() error { return unmountTree(target) })
	return nil
}

// bind binds each host path into share at its Rel, nosuid and nodev, and
// read-only (with every submount) when asked: virtiofsd writes through
// these as root.
func (h *hostSide) bind(binds []plan.Bind) error {
	for _, b := range binds {
		target := filepath.Join(h.share, b.Rel)
		fi, err := os.Stat(b.Source)
		if err != nil {
			return fmt.Errorf("bind %s: %w", b.Source, err)
		}
		if err := mountpoint(target, fi.IsDir()); err != nil {
			return fmt.Errorf("bind %s: %w", b.Source, err)
		}
		flags := uintptr(unix.MS_BIND)
		if b.Recursive {
			flags |= unix.MS_REC
		}
		if err := unix.Mount(b.Source, target, "", flags, ""); err != nil {
			return fmt.Errorf("bind %s: %w", b.Source, err)
		}
		h.undo = append(h.undo, func() error { return unmountTree(target) })
		if err := restrict(target, b.ReadOnly, b.Recursive); err != nil {
			return fmt.Errorf("bind %s: %w", b.Source, err)
		}
	}
	return nil
}

// restrict makes a bind nosuid and nodev (and read-only), with its
// submounts when recursive. Kernels before 5.12 lack mount_setattr: there
// only the top mount is changed.
func restrict(target string, ro, recursive bool) error {
	attr := uint64(unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV)
	if ro {
		attr |= unix.MOUNT_ATTR_RDONLY
	}
	var at uint
	if recursive {
		at = unix.AT_RECURSIVE
	}
	err := unix.MountSetattr(-1, target, at|unix.AT_SYMLINK_NOFOLLOW, &unix.MountAttr{Attr_set: attr})
	if !errors.Is(err, unix.ENOSYS) {
		return err
	}
	flags := uintptr(unix.MS_BIND | unix.MS_REMOUNT | unix.MS_NOSUID | unix.MS_NODEV)
	if ro {
		flags |= unix.MS_RDONLY
	}
	return unix.Mount("", target, "", flags, "")
}

// seal makes the top of the shared directory read-only, so the guest can't
// add, rename or replace anything there; rootfs and the binds are mounts of
// their own and keep their modes.
func (h *hostSide) seal() error {
	if err := unix.Mount(h.share, h.share, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("seal the shared directory: %w", err)
	}
	h.undo = append(h.undo, func() error { return unmountTree(h.share) })
	err := unix.Mount("", h.share, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, "")
	if err != nil {
		return fmt.Errorf("seal the shared directory: %w", err)
	}
	return nil
}

func mountpoint(p string, dir bool) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if dir {
		return os.Mkdir(p, 0o700)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_RDONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// unmountTree unmounts every mount at or under target, deepest first, as
// mountinfo lists them: no path is resolved, and no symlink followed.
// Mounts can be stacked (the seal covers the originals), so it goes again
// while there are any left.
func unmountTree(target string) error {
	var last error
	for range 8 {
		mounts, err := mountinfo.GetMounts(func(m *mountinfo.Info) (skip, stop bool) {
			return !under(m.Mountpoint, target), false
		})
		if err != nil {
			return err
		}
		if len(mounts) == 0 {
			return nil
		}
		last = unmountAll(mounts)
	}
	if last == nil {
		last = fmt.Errorf("mounts left under %s", target)
	}
	return last
}

func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

func unmountAll(mounts []*mountinfo.Info) error {
	sort.Slice(mounts, func(i, j int) bool { return len(mounts[i].Mountpoint) > len(mounts[j].Mountpoint) })
	var errs []error
	for _, m := range mounts {
		err := unix.Unmount(m.Mountpoint, unix.UMOUNT_NOFOLLOW)
		if err != nil && !errors.Is(err, unix.EINVAL) {
			err = unix.Unmount(m.Mountpoint, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
		}
		if err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
			errs = append(errs, fmt.Errorf("unmount %s: %w", m.Mountpoint, err))
		}
	}
	return errors.Join(errs...)
}

// release undoes the mounts, then removes the directory without ever
// recursing: a mount that is still there makes removal fail rather than
// delete what it shows. What fails is kept, so a later call retries it.
func (h *hostSide) release() error {
	var errs []error
	var left []func() error
	for i := len(h.undo) - 1; i >= 0; i-- {
		if err := h.undo[i](); err != nil {
			errs = append(errs, err)
			left = append([]func() error{h.undo[i]}, left...)
		}
	}
	h.undo = left
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return removeState(h.dir)
}

// removeState removes a container's state directory: its files, and the
// shared directory's (now unmounted) mount points, one entry at a time.
// os.Remove on a symlink removes the link.
func removeState(dir string) error {
	share := filepath.Join(dir, "share")
	if entries, err := os.ReadDir(filepath.Join(share, "m")); err == nil {
		for _, e := range entries {
			if err := os.Remove(filepath.Join(share, "m", e.Name())); err != nil {
				return err
			}
		}
	}
	pod := []string{filepath.Join(share, proto.MembersDir), filepath.Join(dir, membersAlias)} // a pod VM's, unmounted
	for _, p := range append(pod, filepath.Join(share, "m"), filepath.Join(share, proto.RootfsDir), share) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			return fmt.Errorf("unexpected directory %s in %s", e.Name(), dir)
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}
