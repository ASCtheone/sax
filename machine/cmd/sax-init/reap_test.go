package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestParseStat(t *testing.T) {
	tests := []struct {
		in    string
		state byte
		ppid  int
		ok    bool
	}{
		{"42 (sh) S 1 42 42 0", 'S', 1, true},
		{"7 (containerd-shim) Z 1 7 7", 'Z', 1, true},
		{"9 (a (weird) name) Z 3 9", 'Z', 3, true},
		{"garbage", 0, 0, false},
		{"5 (x) ZZ 1", 0, 0, false},
	}
	for _, tt := range tests {
		s, p, ok := parseStat([]byte(tt.in))
		if s != tt.state || p != tt.ppid || ok != tt.ok {
			t.Errorf("parseStat(%q) = %c %d %v", tt.in, s, p, ok)
		}
	}
}

func TestZombieChildren(t *testing.T) {
	dir := t.TempDir()
	for pid, stat := range map[string]string{
		"10": "10 (shim) Z 1 10", "11": "11 (sleep) S 1 11", "12": "12 (x) Z 5 12", "13": "13 (y) Z 1 13",
	} {
		if err := os.MkdirAll(filepath.Join(dir, pid), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, pid, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := zombieChildren(dir, 1)
	slices.Sort(got)
	if !reflect.DeepEqual(got, []int{10, 13}) {
		t.Fatalf("zombies = %v", got)
	}
}

func TestUntrackKeepsReusedPID(t *testing.T) {
	older, newer := &exec.Cmd{Process: &os.Process{Pid: 4242}}, &exec.Cmd{Process: &os.Process{Pid: 4242}}
	procMu.Lock()
	tracked[4242] = newer // the pid came back for a newer child
	procMu.Unlock()
	untrack(older)
	procMu.Lock()
	defer procMu.Unlock()
	if tracked[4242] != newer {
		t.Fatal("untrack of an old command dropped the newer child")
	}
	delete(tracked, 4242)
}
