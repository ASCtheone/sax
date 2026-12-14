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

// A CPU that shows up after the request still comes online.
func TestOnlineForLateCPU(t *testing.T) {
	defer func(d string) { sysDir = d }(sysDir)
	sysDir = t.TempDir()
	late := filepath.Join(sysDir, "devices/system/cpu/cpu3/online")
	go func() { time.Sleep(20 * time.Millisecond); writeFile(t, late, "0\n") }()
	onlineFor(100*time.Millisecond, 5*time.Millisecond)
	if b, _ := os.ReadFile(late); string(b) != "1" {
		t.Fatalf("late cpu %q", b)
	}
}

func TestWatchOOM(t *testing.T) {
	vmstat := filepath.Join(t.TempDir(), "vmstat")
	if oomKills(vmstat) != 0 {
		t.Fatal("missing vmstat")
	}
	writeFile(t, vmstat, "nr_free_pages 1\noom_kill 0\n")
	got := make(chan int64, 4)
	stop := make(chan struct{})
	go watchOOM(vmstat, 5*time.Millisecond, func(n int64) { got <- n }, stop)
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
