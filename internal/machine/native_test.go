//go:build !windows

package machine

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNative(t *testing.T) {
	defer func(g string) { goos = g }(goos)
	goos = "linux"
	if !Native(DefaultName) || Native("other") {
		t.Fatal("linux: only the default machine is the host engine")
	}
	goos = "darwin"
	if Native(DefaultName) {
		t.Fatal("darwin: machines are VMs")
	}
}

func TestNativeSockets(t *testing.T) {
	t.Setenv("SAX_ENGINE_SOCK", "")
	t.Setenv("SAX_BUILDKIT_SOCK", "")
	if e, b := NativeSockets(); e != "/run/sax/engine.sock" || b != "/run/sax/buildkit/buildkitd.sock" {
		t.Fatalf("defaults %s %s", e, b)
	}
	t.Setenv("SAX_ENGINE_SOCK", "/x/e.sock")
	t.Setenv("SAX_BUILDKIT_SOCK", "/x/b.sock")
	if e, b := NativeSockets(); e != "/x/e.sock" || b != "/x/b.sock" {
		t.Fatalf("env %s %s", e, b)
	}
}

func TestCheckSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "saxsock") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")

	if err := CheckSocket(sock, "sax-engine"); !errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), "systemctl enable --now sax-engine") {
		t.Fatalf("missing: %v", err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := CheckSocket(sock, "sax-engine"); err != nil {
		t.Fatalf("listening: %v", err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(sock, 0); err != nil {
			t.Fatal(err)
		}
		if err := CheckSocket(sock, "sax-engine"); !errors.Is(err, ErrNoAccess) || !strings.Contains(err.Error(), "usermod -aG sax") {
			t.Fatalf("no access: %v", err)
		}
		// a directory the user can't search (/run/sax 0750 root): stat fails
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		err := CheckSocket(sock, "sax-engine")
		os.Chmod(dir, 0o700)
		if !errors.Is(err, ErrNoAccess) || !strings.Contains(err.Error(), "usermod -aG sax") {
			t.Fatalf("no access to the directory: %v", err)
		}
	}
	ln.Close()
	if err := CheckSocket(sock, "sax-engine"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stale socket: %v", err)
	}
}
