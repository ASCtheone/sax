//go:build linux

package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	newRoot      = "/newroot"
	rootMovedEnv = "SAX_ROOT_MOVED"
)

// moveRootToTmpfs copies the initramfs into a tmpfs and makes that the root,
// then re-executes /init. The initramfs root cannot be pivot_root'ed, which
// runc needs; a tmpfs mount can. Only returns on failure.
func moveRootToTmpfs() error {
	if err := os.MkdirAll(newRoot, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", newRoot, err)
	}
	if err := unix.Mount("tmpfs", newRoot, "tmpfs", 0, "mode=0755"); err != nil {
		return fmt.Errorf("mount tmpfs: %w", err)
	}
	if err := copyTree("/", newRoot); err != nil {
		return fmt.Errorf("copy root: %w", err)
	}
	return enterRoot(newRoot, "/init")
}

// enterRoot makes dir the root (MS_MOVE + chroot) and re-executes sax-init
// from initPath inside it. Only returns on failure.
func enterRoot(dir, initPath string) error {
	if err := os.Chdir(dir); err != nil {
		return fmt.Errorf("chdir: %w", err)
	}
	if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("move root: %w", err)
	}
	if err := unix.Chroot("."); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("chdir /: %w", err)
	}
	env := append(os.Environ(), rootMovedEnv+"=1")
	return syscall.Exec(initPath, os.Args, env)
}

// copyTree copies dirs, regular files, symlinks and device nodes from src
// into dst, skipping dst itself.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dst {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		return copyEntry(p, filepath.Join(dst, rel))
	})
}

func copyEntry(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	mode := fi.Mode()
	switch {
	case mode.IsDir():
		return os.MkdirAll(to, mode.Perm())
	case mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		return os.Symlink(target, to)
	case mode&fs.ModeDevice != 0:
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: no stat", from)
		}
		return unix.Mknod(to, st.Mode, int(st.Rdev))
	case mode.IsRegular():
		return copyFile(from, to, mode.Perm())
	}
	return nil // sockets, fifos: nothing in the initramfs
}

func copyFile(from, to string, perm fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
