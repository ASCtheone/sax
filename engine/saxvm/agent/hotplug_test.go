//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOnlineAll(t *testing.T) {
	defer func(d string) { sysDir = d }(sysDir)
	sysDir = t.TempDir()
	cpu := filepath.Join(sysDir, "devices/system/cpu")
	mem := filepath.Join(sysDir, "devices/system/memory")
	writeFile(t, filepath.Join(cpu, "cpu1/online"), "1\n")
	writeFile(t, filepath.Join(cpu, "cpu2/online"), "0\n")
	writeFile(t, filepath.Join(mem, "memory7/state"), "offline\n")
	writeFile(t, filepath.Join(mem, "memory8/state"), "online\n")
	if n := onlineAll(); n != 2 {
		t.Fatalf("onlined %d", n)
	}
	for p, want := range map[string]string{"cpu/cpu2/online": "1", "memory/memory7/state": "online", "cpu/cpu1/online": "1\n"} {
		b, _ := os.ReadFile(filepath.Join(sysDir, "devices/system", p))
		if string(b) != want {
			t.Errorf("%s = %q", p, b)
		}
	}
}

func TestWatchOOM(t *testing.T) {
	defer func(p string, i time.Duration) { vmstat, oomInterval = p, i }(vmstat, oomInterval)
	vmstat, oomInterval = filepath.Join(t.TempDir(), "vmstat"), 5*time.Millisecond
	if oomKills() != 0 {
		t.Fatal("missing vmstat")
	}
	writeFile(t, vmstat, "nr_free_pages 1\noom_kill 0\n")
	got := make(chan int64, 4)
	stop := make(chan struct{})
	go watchOOM(func(n int64) { got <- n }, stop)
	defer close(stop)
	writeFile(t, vmstat, "nr_free_pages 1\noom_kill 2\n")
	select {
	case n := <-got:
		if n != 2 {
			t.Fatalf("count %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no report")
	}
	select {
	case n := <-got:
		t.Fatalf("reported again: %d", n)
	case <-time.After(50 * time.Millisecond):
	}
}
