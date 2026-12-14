//go:build linux

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseStat(t *testing.T) {
	cases := []struct {
		in    string
		state byte
		ppid  int
		ok    bool
	}{
		{"12 (sh) Z 1 12 12", 'Z', 1, true},
		{"13 (a (b) c) S 7 13", 'S', 7, true},
		{"14 sh Z 1", 0, 0, false},
		{"15 (sh) Z x", 0, 0, false},
	}
	for _, c := range cases {
		s, p, ok := parseStat([]byte(c.in))
		if s != c.state || p != c.ppid || ok != c.ok {
			t.Errorf("%q: %c %d %v", c.in, s, p, ok)
		}
	}
}

func TestZombieChildren(t *testing.T) {
	dir := t.TempDir()
	for pid, stat := range map[string]string{"10": "10 (a) Z 1 0", "11": "11 (b) S 1 0", "12": "12 (c) Z 2 0", "self": "x"} {
		_ = os.MkdirAll(filepath.Join(dir, pid), 0o755)
		_ = os.WriteFile(filepath.Join(dir, pid, "stat"), []byte(stat), 0o644)
	}
	if got := zombieChildren(dir, 1); !reflect.DeepEqual(got, []int{10}) {
		t.Fatalf("got %v", got)
	}
	if zombieChildren(filepath.Join(dir, "none"), 1) != nil {
		t.Fatal("missing proc dir gave pids")
	}
}

func TestTrackedNotReaped(t *testing.T) {
	cmd := exec.Command("/bin/true")
	if err := startTracked(cmd); err != nil {
		t.Fatal(err)
	}
	// the reaper must leave our child for cmd.Wait
	reapOrphans("/proc")
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	untrack(cmd)
	if len(tracked) != 0 {
		t.Fatalf("still tracked: %v", tracked)
	}
}
