//go:build linux

package shim

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/moby/sys/mountinfo"
	"golang.org/x/sys/unix"

	"github.com/asc/sax/engine/saxvm/plan"
)

func needRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root (mounts)")
	}
}

func mounted(t *testing.T, p string) bool {
	t.Helper()
	ok, err := mountinfo.Mounted(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return ok
}

// The guest shares the directory: once sealed it can't add or replace
// anything at its top, the binds keep their modes, and cleanup unmounts
// only what the host mounted, leaving nothing behind.
func TestHostSide(t *testing.T) {
	needRoot(t)
	base := t.TempDir()
	rootSrc := filepath.Join(base, "rootsrc")
	data := filepath.Join(base, "data")
	ro := filepath.Join(base, "ro")
	for _, d := range []string{rootSrc, data, ro} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h, err := newHostSide(filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.mountRootfs(nil, rootSrc); err != nil {
		t.Fatal(err)
	}
	binds := []plan.Bind{{Source: data, Rel: "m/0", Recursive: true}, {Source: ro, Rel: "m/1", ReadOnly: true}}
	if err := h.bind(binds); err != nil {
		t.Fatal(err)
	}
	if err := h.seal(); err != nil {
		t.Fatal(err)
	}
	// the top is read-only, the rootfs and a writable bind aren't
	if err := os.Symlink("/", filepath.Join(h.share, "m", "9")); !errors.Is(err, unix.EROFS) {
		t.Fatalf("symlink at the top: %v", err)
	}
	if err := os.Rename(filepath.Join(h.share, "m"), filepath.Join(h.share, "x")); !errors.Is(err, unix.EROFS) {
		t.Fatalf("rename at the top: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.share, "rootfs", "f"), nil, 0o600); err != nil {
		t.Fatalf("rootfs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.share, "m", "0", "f"), nil, 0o600); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.share, "m", "1", "f"), nil, 0o600); !errors.Is(err, unix.EROFS) {
		t.Fatalf("read-only bind: %v", err)
	}
	if err := h.release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state left: %v", err)
	}
	for _, p := range []string{rootSrc, data} {
		if _, err := os.Stat(filepath.Join(p, "f")); err != nil {
			t.Fatalf("host file gone: %v", err)
		}
	}
}

// Cleanup acts on mountinfo, never on a path in the share: a symlink there
// pointing at a host mount is removed, not followed.
func TestUnmountTreeIgnoresSymlinks(t *testing.T) {
	needRoot(t)
	base := t.TempDir()
	victim := filepath.Join(base, "victim")
	share := filepath.Join(base, "state", "share")
	for _, d := range []string{victim, filepath.Join(share, "m")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount("tmpfs", victim, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(victim, unix.MNT_DETACH)
	if err := os.Symlink(victim, filepath.Join(share, "m", "0")); err != nil {
		t.Fatal(err)
	}
	if err := unmountTree(share); err != nil {
		t.Fatal(err)
	}
	if err := removeState(filepath.Join(base, "state")); err != nil {
		t.Fatal(err)
	}
	if !mounted(t, victim) {
		t.Fatal("the symlink's target was unmounted")
	}
}

func TestRestrictRecursive(t *testing.T) {
	needRoot(t)
	base := t.TempDir()
	src, sub, target := filepath.Join(base, "src"), filepath.Join(base, "src", "sub"), filepath.Join(base, "t")
	for _, d := range []string{sub, target} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount("tmpfs", sub, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(sub, unix.MNT_DETACH)
	if err := unix.Mount(src, target, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unmountTree(target) }()
	if err := restrict(target, true, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "sub", "f"), nil, 0o600); !errors.Is(err, unix.EROFS) {
		t.Fatalf("submount of a read-only bind is writable: %v", err)
	}
	if !mounted(t, sub) {
		t.Fatal("source submount gone")
	}
}
