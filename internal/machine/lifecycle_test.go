//go:build !windows

package machine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeHelper is a stand-in for sax-machine -daemon: it publishes
// machine.json with its pid in -state DIR and removes it on SIGTERM.
const fakeHelper = `#!/bin/sh
state=""
while [ $# -gt 0 ]; do [ "$1" = "-state" ] && state="$2"; shift; done
[ -n "$FAKE_FAIL" ] && { echo "boom: no kernel" >&2; exit 3; }
trap 'rm -f "$state/machine.json"; exit 0' TERM
printf '{"pid": %d, "boot_ms": 5, "cpus": 2, "mem_mib": 2048, "sockets": {"containerd": "%s/containerd.sock"}}\n' $$ "$state" > "$state/machine.json.tmp"
mv "$state/machine.json.tmp" "$state/machine.json"
while :; do sleep 0.05; done
`

func testManager(t *testing.T) (*Manager, Assets) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "saxmachine")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	helper := filepath.Join(root, "sax-machine")
	if err := os.WriteFile(helper, []byte(fakeHelper), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Manager{Root: filepath.Join(root, "machines"), Home: "/home/x"}, Assets{Helper: helper, Kernel: "/k", Initrd: "/i", Image: "/r"}
}

func TestStartStatusStop(t *testing.T) {
	m, a := testManager(t)
	info, err := m.Start("default", DefaultConfig(), a, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if info.State != Running || info.Status == nil || info.Status.PID == 0 {
		t.Fatalf("after start: %+v", info)
	}
	if got := info.Status.Sockets["containerd"]; got != filepath.Join(m.Dir("default"), "containerd.sock") {
		t.Fatalf("containerd socket = %q", got)
	}
	again, err := m.Start("default", DefaultConfig(), a, 5*time.Second)
	if err != nil || again.Status.PID != info.Status.PID {
		t.Fatalf("second start should return the running machine: %+v %v", again, err)
	}
	list, err := m.List()
	if err != nil || len(list) != 1 || list[0].Name != "default" || list[0].State != Running {
		t.Fatalf("List = %+v %v", list, err)
	}
	if err := m.Stop("default", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	st, err := m.Status("default")
	if err != nil || st.State != Stopped {
		t.Fatalf("after stop: %+v %v", st, err)
	}
	if err := m.Stop("default", time.Second); err != nil {
		t.Fatalf("stopping a stopped machine should be a no-op: %v", err)
	}
}

func TestStartReportsHelperFailure(t *testing.T) {
	m, a := testManager(t)
	t.Setenv("FAKE_FAIL", "1")
	_, err := m.Start("default", DefaultConfig(), a, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "boom: no kernel") {
		t.Fatalf("want helper output in error, got %v", err)
	}
}

func TestStartRejectsBadInput(t *testing.T) {
	m, a := testManager(t)
	if _, err := m.Start("Bad Name", DefaultConfig(), a, time.Second); err == nil {
		t.Fatal("bad name accepted")
	}
	if _, err := m.Start("default", Config{}, a, time.Second); err == nil {
		t.Fatal("invalid config accepted")
	}
}

func TestStaleStatusIsCleaned(t *testing.T) {
	m, _ := testManager(t)
	dir := m.Dir("old")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, statusFile), []byte(`{"pid": 999999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := m.Status("old")
	if err != nil || st.State != Stopped {
		t.Fatalf("stale machine = %+v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dir, statusFile)); !os.IsNotExist(err) {
		t.Fatal("stale status file not removed")
	}
}

func TestRemove(t *testing.T) {
	m, a := testManager(t)
	if _, err := m.Start("gone", DefaultConfig(), a, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("gone"); err == nil {
		t.Fatal("removing a running machine should fail")
	}
	if err := m.Stop("gone", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.Dir("gone")); !os.IsNotExist(err) {
		t.Fatal("machine dir still there")
	}
	if err := m.Remove("never"); err == nil {
		t.Fatal("removing an unknown machine should fail")
	}
}
