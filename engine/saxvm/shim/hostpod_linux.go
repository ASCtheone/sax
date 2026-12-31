//go:build linux

package shim

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/containerd/containerd/v2/core/mount"
	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/saxvm/plan"
	"github.com/asc/sax/engine/saxvm/proto"
)

// A pod VM's members are added to its shared directory while virtiofsd
// serves it. share/c is a small tmpfs, shared (mount propagation), so what
// is mounted there later reaches virtiofsd's namespace; the guest sees it
// read-only and can't add or replace anything in it. The host makes its
// directories through a private alias of the same tmpfs (dir/members),
// and mounts each part there first, restricted (nosuid, nodev, read-only),
// before binding it into share/c: a copy propagated to virtiofsd keeps the
// flags of the mount it was made from.

const membersAlias = "members"

// preparePod mounts share/c and its alias; before seal.
func (h *hostSide) preparePod() error {
	c := filepath.Join(h.share, proto.MembersDir)
	alias := filepath.Join(h.dir, membersAlias)
	for _, d := range []string{c, alias} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return fmt.Errorf("pod directory: %w", err)
		}
	}
	h.undo = append(h.undo, func() error { return removeDirs(c, alias) })
	if err := unix.Mount("tmpfs", c, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=700,size=1m"); err != nil {
		return fmt.Errorf("pod directory: %w", err)
	}
	h.undo = append(h.undo, func() error { return unmountTree(c) })
	if err := unix.Mount(c, alias, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("pod directory: %w", err)
	}
	h.undo = append(h.undo, func() error { return unmountTree(alias) })
	if err := unix.Mount("", alias, "", unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("pod directory: %w", err)
	}
	if err := unix.Mount("", c, "", unix.MS_SHARED, ""); err != nil {
		return fmt.Errorf("pod directory: %w", err)
	}
	return nil
}

// sealPod makes share/c read-only as the guest sees it; after seal. The
// read-only flag is the mount's, so the alias stays writable.
func (h *hostSide) sealPod() error {
	c := filepath.Join(h.share, proto.MembersDir)
	if err := unix.Mount("", c, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("seal the pod directory: %w", err)
	}
	return nil
}

// addMember shares member n's root and binds into share/c/n; it returns
// what takes them away again.
func (h *hostSide) addMember(n int, rootfs []mount.Mount, bundleRoot string, binds []plan.Bind) (func() error, error) {
	rel := proto.MemberDir(n)
	staged := filepath.Join(h.dir, membersAlias, strconv.Itoa(n))
	target := filepath.Join(h.share, rel)
	undo := func() error {
		err := errors.Join(unmountTree(target), unmountTree(staged))
		if err != nil {
			return err
		}
		return removeMemberDirs(staged)
	}
	if err := h.addMemberParts(staged, target, rel, rootfs, bundleRoot, binds); err != nil {
		return nil, errors.Join(err, undo())
	}
	return undo, nil
}

func (h *hostSide) addMemberParts(staged, target, rel string, rootfs []mount.Mount, bundleRoot string, binds []plan.Bind) error {
	if err := os.MkdirAll(filepath.Join(staged, proto.RootfsDir), 0o700); err != nil {
		return err
	}
	root := filepath.Join(staged, proto.RootfsDir)
	var err error
	if len(rootfs) > 0 {
		err = mount.All(rootfs, root)
	} else {
		err = unix.Mount(bundleRoot, root, "", unix.MS_BIND|unix.MS_REC, "")
	}
	if err != nil {
		return fmt.Errorf("mount the rootfs: %w", err)
	}
	if err := shareStaged(root, filepath.Join(target, proto.RootfsDir)); err != nil {
		return fmt.Errorf("share the rootfs: %w", err)
	}
	for _, b := range binds {
		sub, ok := strings.CutPrefix(b.Rel, rel+"/")
		if !ok {
			return fmt.Errorf("bind %s: %s is not the member's", b.Source, b.Rel)
		}
		if err := stageBind(b, filepath.Join(staged, sub), filepath.Join(target, sub)); err != nil {
			return fmt.Errorf("bind %s: %w", b.Source, err)
		}
	}
	return nil
}

// stageBind binds b's source at staged, restricts it, and shares it at
// target (the same tmpfs entry, seen through share/c).
func stageBind(b plan.Bind, staged, target string) error {
	fi, err := os.Stat(b.Source)
	if err != nil {
		return err
	}
	if err := mountpoint(staged, fi.IsDir()); err != nil {
		return err
	}
	flags := uintptr(unix.MS_BIND)
	if b.Recursive {
		flags |= unix.MS_REC
	}
	if err := unix.Mount(b.Source, staged, "", flags, ""); err != nil {
		return err
	}
	if err := restrict(staged, b.ReadOnly, b.Recursive); err != nil {
		return err
	}
	return shareStaged(staged, target)
}

// shareStaged binds a staged mount (with its submounts) into share/c.
func shareStaged(staged, target string) error {
	return unix.Mount(staged, target, "", unix.MS_BIND|unix.MS_REC, "")
}

// removeMemberDirs removes a member's (unmounted) directories in the
// alias, one entry at a time and never recursing: what is still mounted
// makes it fail rather than be deleted.
func removeMemberDirs(staged string) error {
	m := filepath.Join(staged, "m")
	if entries, err := os.ReadDir(m); err == nil {
		for _, e := range entries {
			if err := os.Remove(filepath.Join(m, e.Name())); err != nil {
				return err
			}
		}
	}
	return removeDirs(m, filepath.Join(staged, proto.RootfsDir), staged)
}

// removeDirs removes empty directories; missing ones are fine.
func removeDirs(dirs ...string) error {
	for _, d := range dirs {
		if err := os.Remove(d); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
