//go:build !windows && !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/machine"
)

// onLinux makes sax act as on Linux, with the host engine's sockets in a
// fresh directory (served when serve is true).
func onLinux(t *testing.T, serve bool) (engine, buildkit string) {
	t.Helper()
	t.Cleanup(machine.OverrideOS("linux"))
	dir, err := os.MkdirTemp("", "saxn") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	engine, buildkit = filepath.Join(dir, "e.sock"), filepath.Join(dir, "b.sock")
	t.Setenv("SAX_ENGINE_SOCK", engine)
	t.Setenv("SAX_BUILDKIT_SOCK", buildkit)
	if serve {
		for _, p := range []string{engine, buildkit} {
			ln, err := net.Listen("unix", p)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
		}
	}
	return engine, buildkit
}

func TestNativeContext(t *testing.T) {
	engine, _ := onLinux(t, false)
	root, cfg := t.TempDir(), t.TempDir() // no machine directories on Linux
	var out bytes.Buffer
	if code := runCMContext(root, cfg, nil, &out); code != 0 || !strings.Contains(out.String(), "unix://"+engine) {
		t.Fatalf("context use: %d %s", code, out.String())
	}
	if cur, _ := machine.CurrentDockerContext(cfg); cur != "sax" {
		t.Fatalf("current context = %q", cur)
	}
	if code := runCMContext(root, cfg, []string{"other"}, &out); code != 1 {
		t.Fatal("a VM machine name on Linux")
	}
}

func TestNativeMachine(t *testing.T) {
	onLinux(t, false)
	var out bytes.Buffer
	if code := doCMMachine([]string{"status", "--json"}, &out); code != 0 {
		t.Fatalf("status: %d", code)
	}
	var st nativeStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st.State != "stopped" || !st.Native || !strings.Contains(st.Error, "systemctl enable --now sax-engine") {
		t.Fatalf("status = %+v (%v)", st, err)
	}
	if code := doCMMachine([]string{"status"}, &out); code != 1 {
		t.Fatalf("status of a stopped engine exits %d", code)
	}
	for _, cmd := range []string{"start", "ssh", "rm"} {
		if code := doCMMachine([]string{cmd}, &out); code != 1 {
			t.Fatalf("%s: %d", cmd, code)
		}
	}
	if code := doCMMachine([]string{"status", "vm2"}, &out); code != 1 {
		t.Fatal("a VM machine name on Linux")
	}

	onLinux(t, true)
	out.Reset()
	if code := doCMMachine([]string{"status"}, &out); code != 0 || !strings.Contains(out.String(), "machine default: running") {
		t.Fatalf("running: %d %s", code, out.String())
	}
}

func TestNativeSocketsForCompose(t *testing.T) {
	engine, buildkit := onLinux(t, false)
	if got, err := cmmSocketReal("default"); err != nil || got != engine {
		t.Fatalf("compose socket = %q %v", got, err)
	}
	if _, err := cmmSocketReal("vm2"); err == nil {
		t.Fatal("a VM machine name on Linux")
	}
	if _, err := machineBuildkit("default"); err == nil || !strings.Contains(err.Error(), "sax-buildkitd") {
		t.Fatalf("buildkit not running: %v", err)
	}
	onLinux(t, true)
	_, buildkit = machine.NativeSockets()
	if addr, err := machineBuildkit("default"); err != nil || addr != "unix://"+buildkit {
		t.Fatalf("buildkit = %q %v", addr, err)
	}
}
