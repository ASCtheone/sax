package containerfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/moby/sys/mountinfo"
	"github.com/moby/sys/symlink"
	"golang.org/x/sys/unix"
)

func init() {
	// Keep main on the startup thread, so a view's thread is never it:
	// /proc/self shows the startup thread's mount namespace (see moby's
	// daemon/internal/unshare).
	runtime.LockOSThread()
}

// Open builds the view of the tree mounted at rootfs, with binds mounted
// on it (parents before children). A bind whose source is gone is
// skipped. The caller keeps rootfs mounted until Close returns.
func Open(rootfs string, binds []Bind) (*View, error) {
	v := &View{todo: make(chan future), done: make(chan error)}
	started := make(chan error)
	go func() {
		// Never unlocked: Go discards the thread with its namespace and
		// root when this goroutine ends.
		runtime.LockOSThread()
		if err := unix.Unshare(unix.CLONE_NEWNS | unix.CLONE_FS); err != nil {
			started <- fmt.Errorf("unshare mount namespace: %w", err)
			return
		}
		if err := setup(rootfs, binds); err != nil {
			started <- err
			return
		}
		close(started)
		v.serve()
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return v, nil
}

// setup runs in the new namespace: nothing it mounts reaches the machine.
func setup(rootfs string, binds []Bind) error {
	if err := unix.Mount("", "/", "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return fmt.Errorf("open container root: %w", err)
	}
	defer root.Close()
	for _, b := range binds {
		if err := bind(rootfs, root, b); err != nil {
			return fmt.Errorf("mount %s: %w", b.Destination, err)
		}
	}
	return switchRoot(rootfs)
}

// bind mounts b.Source at b.Destination resolved inside rootfs. The
// target is opened through root, so a symlink cannot lead outside, and
// the mount is built detached (read-only, recursively, before anyone can
// write) and moved onto that open target: a path swapped meanwhile by a
// live container cannot redirect it.
func bind(rootfs string, root *os.Root, b Bind) error {
	st, err := os.Stat(b.Source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	resolved, err := symlink.FollowSymlinkInScope(filepath.Join(rootfs, b.Destination), rootfs)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(rootfs, resolved)
	if err != nil {
		return err
	}
	if err := createIfNotExists(root, rel, st.IsDir()); err != nil {
		return err
	}
	target, err := root.OpenFile(rel, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer target.Close()
	tree, err := unix.OpenTree(unix.AT_FDCWD, b.Source, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_RECURSIVE)
	if err != nil {
		return fmt.Errorf("clone %s: %w", b.Source, err)
	}
	defer unix.Close(tree)
	if !b.RW {
		attr := &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY}
		if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH|unix.AT_RECURSIVE, attr); err != nil {
			return fmt.Errorf("make read-only: %w", err)
		}
	}
	return unix.MoveMount(tree, "", int(target.Fd()), "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
}

func createIfNotExists(root *os.Root, rel string, dir bool) error {
	if dir {
		return root.MkdirAll(rel, 0o755)
	}
	if parent := filepath.Dir(rel); parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// switchRoot makes path the thread's root: pivot_root when it can,
// chroot otherwise (as moby's mounttree.SwitchRoot).
func switchRoot(path string) error {
	if mounted, _ := mountinfo.Mounted(path); !mounted {
		if err := unix.Mount(path, path, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return chroot(path)
		}
	}
	pivot, err := os.MkdirTemp(path, ".pivot_root")
	if err != nil { // a read-only rootfs
		return chroot(path)
	}
	if err := unix.PivotRoot(path, pivot); err != nil {
		_ = os.Remove(pivot)
		return chroot(path)
	}
	old := filepath.Join("/", filepath.Base(pivot))
	if err := unix.Chdir("/"); err != nil {
		return fmt.Errorf("chdir to new root: %w", err)
	}
	if err := unix.Mount("", old, "", unix.MS_PRIVATE|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("make old root private: %w", err)
	}
	if err := unix.Unmount(old, unix.MNT_DETACH); err != nil {
		return fmt.Errorf("unmount old root: %w", err)
	}
	return os.Remove(old)
}

func chroot(path string) error {
	if err := unix.Chroot(path); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	return unix.Chdir("/")
}
