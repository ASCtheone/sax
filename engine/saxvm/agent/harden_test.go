//go:build linux

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMaskAndReadonlyPaths(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (mounts)")
	}
	root := t.TempDir()
	for _, d := range []string{"proc/acpi", "proc/sys/kernel"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"proc/kcore", "proc/acpi/x", "proc/sys/kernel/v"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		for _, m := range []string{"proc/kcore", "proc/acpi", "proc/sys"} {
			_ = unix.Unmount(filepath.Join(root, m), unix.MNT_DETACH)
		}
	}()
	if err := maskPaths(root, []string{"/proc/kcore", "/proc/acpi", "/proc/missing"}, "/dev/null"); err != nil {
		t.Fatal(err)
	}
	if err := readonlyPaths(root, []string{"/proc/sys", "/proc/missing"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "proc/kcore")); len(b) != 0 {
		t.Fatalf("kcore: %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "proc/acpi/x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("acpi: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/sys/kernel/v"), nil, 0o644); !errors.Is(err, unix.EROFS) {
		t.Fatalf("read-only: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "proc/sys/kernel/v")); string(b) != "secret" {
		t.Fatalf("read-only content: %q", b)
	}
}

// emptyInitramfs removes files and directories on the root's device, and
// leaves mount points (and what is in them) alone.
func TestEmptyInitramfs(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (mounts)")
	}
	top := t.TempDir()
	if err := unix.Mount("tmpfs", top, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(top, unix.MNT_DETACH)
	mnt := filepath.Join(top, "proc")
	for _, d := range []string{"a/b", "proc"} {
		_ = os.MkdirAll(filepath.Join(top, d), 0o755)
	}
	_ = os.WriteFile(filepath.Join(top, "init"), []byte("agent"), 0o755)
	_ = os.WriteFile(filepath.Join(top, "a/b/f"), nil, 0o644)
	if err := unix.Mount("tmpfs", mnt, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(mnt, unix.MNT_DETACH)
	_ = os.WriteFile(filepath.Join(mnt, "keep"), nil, 0o644)
	if err := emptyInitramfs(top); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(top)
	if len(entries) != 1 || entries[0].Name() != "proc" {
		t.Fatalf("left %v", entries)
	}
	if _, err := os.Stat(filepath.Join(mnt, "keep")); err != nil {
		t.Fatal("removed inside a mount")
	}
}

func TestFromHost(t *testing.T) {
	if !fromHost(&unix.SockaddrVM{CID: hostCID, Port: 1}) || fromHost(&unix.SockaddrVM{CID: 1}) || fromHost(&unix.SockaddrVM{CID: 3}) || fromHost(&unix.SockaddrInet4{}) {
		t.Fatal("peer check")
	}
}
