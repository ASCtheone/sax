//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asc/sax/engine/saxvm/proto"
	"golang.org/x/sys/unix"
)

func needRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root (mounts)")
	}
}

func TestSetupRoot(t *testing.T) {
	needRoot(t)
	share := t.TempDir()
	root := filepath.Join(share, proto.RootfsDir)
	for _, d := range []string{root, filepath.Join(share, "m", "1")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(share, "m", "0"), []byte("nameserver 10.0.0.1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(share, "m", "1", "f"), []byte("data"), 0o644)
	// an absolute symlink in the image must not lead a mount out of root
	_ = os.Symlink("/", filepath.Join(root, "escape"))
	t.Cleanup(func() { _ = unix.Unmount(root, unix.MNT_DETACH) })

	s := proto.Setup{Readonly: true, Mounts: []proto.Mount{
		{Dest: "/proc", Type: "proc", Source: "proc", Options: []string{"nosuid", "noexec", "nodev"}},
		{Dest: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "mode=755"}},
		{Dest: "/dev/shm", Type: "tmpfs", Source: "shm", Options: []string{"size=65536k"}},
		{Dest: "/etc/resolv.conf", Source: "m/0", Bind: true, Options: []string{"ro"}},
		{Dest: "/data", Source: "m/1", Bind: true},
		{Dest: "/escape/saxvm-test", Type: "tmpfs", Source: "tmpfs"},
	}}
	if err := setupRoot(share, root, s); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "etc", "resolv.conf")); err != nil || string(b) != "nameserver 10.0.0.1\n" {
		t.Fatalf("resolv.conf %q %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "resolv.conf"), nil, 0o644); err == nil {
		t.Fatal("read-only bind is writable")
	}
	if err := os.WriteFile(filepath.Join(root, "data", "g"), []byte("x"), 0o644); err != nil {
		t.Fatalf("read-write bind under a read-only root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "proc", "self")); err != nil {
		t.Fatalf("proc: %v", err)
	}
	if l, err := os.Readlink(filepath.Join(root, "dev", "ptmx")); err != nil || l != "pts/ptmx" {
		t.Fatalf("dev/ptmx %q %v", l, err)
	}
	if _, err := os.Stat("/saxvm-test"); err == nil {
		t.Fatal("a mount followed a symlink out of the root")
	}
	if err := os.WriteFile(filepath.Join(root, "new"), nil, 0o644); err == nil {
		t.Fatal("read-only root is writable")
	}
}

func TestSetupRootRefuses(t *testing.T) {
	bad := proto.Setup{Mounts: []proto.Mount{{Dest: "/x", Source: "../../etc", Bind: true}}}
	if err := setupRoot(t.TempDir(), t.TempDir(), bad); err == nil {
		t.Fatal("bind source outside the share accepted")
	}
}
