//go:build linux

package shim

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/containerd/containerd/v2/core/mount"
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
// directory. undo runs in reverse.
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
	h.undo = append(h.undo, func() error { return unmount(target) })
	return nil
}

// bind binds each host path into share at its Rel; read-only binds are
// read-only on the host side too, so virtiofsd can't write them either.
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
		if err := unix.Mount(b.Source, target, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return fmt.Errorf("bind %s: %w", b.Source, err)
		}
		h.undo = append(h.undo, func() error { return unmount(target) })
		if b.ReadOnly {
			if err := unix.Mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
				return fmt.Errorf("bind %s read-only: %w", b.Source, err)
			}
		}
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

func unmount(target string) error {
	if err := mount.UnmountRecursive(target, 0); err != nil {
		return unix.Unmount(target, unix.MNT_DETACH)
	}
	return nil
}

// release undoes the mounts, then removes the directory without ever
// recursing: a mount that is still there makes removal fail rather than
// delete what it shows.
func (h *hostSide) release() error {
	var errs []error
	for i := len(h.undo) - 1; i >= 0; i-- {
		if err := h.undo[i](); err != nil {
			errs = append(errs, err)
		}
	}
	h.undo = nil
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return removeState(h.dir)
}

// removeState removes a container's state directory: its files, and the
// shared directory's (now empty) mount points, one entry at a time.
func removeState(dir string) error {
	share := filepath.Join(dir, "share")
	if entries, err := os.ReadDir(filepath.Join(share, "m")); err == nil {
		for _, e := range entries {
			if err := os.Remove(filepath.Join(share, "m", e.Name())); err != nil {
				return err
			}
		}
	}
	for _, p := range []string{filepath.Join(share, "m"), filepath.Join(share, proto.RootfsDir), share} {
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
