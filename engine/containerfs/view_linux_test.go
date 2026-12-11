package containerfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// TestOpenLinux needs root (mounts); it runs in the sax machine's CI
// container, not on developer machines.
func TestOpenLinux(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for _, mounted := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain dir", true: "mounted rootfs"}[mounted], func(t *testing.T) {
			testOpen(t, mounted)
		})
	}
}

// testOpen checks a view; a mounted rootfs is how a running container's is.
func testOpen(t *testing.T, mounted bool) {
	rootfs, src, ro := t.TempDir(), t.TempDir(), t.TempDir()
	if mounted {
		if err := unix.Mount("tmpfs", rootfs, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		defer unix.Unmount(rootfs, unix.MNT_DETACH)
	}
	// a mount inside a read-only bind is read-only in the view too
	nested := filepath.Join(ro, "nested")
	_ = os.Mkdir(nested, 0o755)
	if err := unix.Mount("tmpfs", nested, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(nested, unix.MNT_DETACH)
	_ = os.WriteFile(filepath.Join(rootfs, "in-root"), []byte("r"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "in-bind"), []byte("b"), 0o644)
	_ = os.Symlink("/real", filepath.Join(rootfs, "link")) // absolute: resolves inside rootfs
	v, err := Open(rootfs, []Bind{
		{Source: src, Destination: "/link/data", RW: true},
		{Source: ro, Destination: "/ro"},
		{Source: "/does/not/exist", Destination: "/gone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = v.Run(context.Background(), func() error {
		if _, err := os.Stat("/in-root"); err != nil {
			return err
		}
		if b, err := os.ReadFile("/real/data/in-bind"); err != nil || string(b) != "b" {
			return errors.New("bind not at the symlink's target inside the root")
		}
		if err := os.WriteFile("/ro/x", nil, 0o644); !errors.Is(err, unix.EROFS) {
			return errors.New("read-only bind writable")
		}
		if err := os.WriteFile("/ro/nested/x", nil, 0o644); !errors.Is(err, unix.EROFS) {
			return errors.New("mount inside a read-only bind writable")
		}
		if err := os.WriteFile("/real/data/new", nil, 0o644); err != nil {
			return errors.New("rw bind not writable: " + err.Error())
		}
		if _, err := os.Stat("/gone"); err == nil {
			return errors.New("missing source mounted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	// nothing reached the machine: the bind exists only in the view
	if _, err := os.Stat(filepath.Join(rootfs, "real/data/in-bind")); err == nil {
		t.Fatal("bind leaked out of the view")
	}
	if _, err := os.Stat("/in-root"); err == nil {
		t.Fatal("chroot leaked to the process")
	}
	if _, err := os.Stat(filepath.Join(src, "new")); err != nil {
		t.Fatal("write through the rw bind lost")
	}
	if m, _ := filepath.Glob(filepath.Join(rootfs, ".pivot_root*")); len(m) != 0 {
		t.Fatalf("pivot dir left: %v", m)
	}
}
