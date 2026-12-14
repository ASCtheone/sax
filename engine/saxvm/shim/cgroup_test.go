package shim

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCgroup(t *testing.T) {
	root := t.TempDir()
	c, err := newCgroup(root, "/bench/c1", 10, 11)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(c.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.stat(); err == nil {
		t.Fatal("stat without memory.current")
	}
	write("memory.current", "1048576\n")
	write("memory.max", "max\n")
	write("memory.stat", "anon 100\nfile 200\ninactive_file 50\nbogus\nshmem x\n")
	write("cpu.stat", "usage_usec 9\nuser_usec 4\nsystem_usec 5\n")
	write("pids.current", "3\n")
	m, err := c.stat()
	if err != nil {
		t.Fatal(err)
	}
	if m.Memory.Usage != 1<<20 || m.Memory.UsageLimit != ^uint64(0) || m.Memory.Anon != 100 || m.Memory.InactiveFile != 50 {
		t.Fatalf("memory %+v", m.Memory)
	}
	if m.CPU.UsageUsec != 9 || m.CPU.SystemUsec != 5 || m.Pids.Current != 3 {
		t.Fatalf("cpu %+v pids %+v", m.CPU, m.Pids)
	}
	for _, f := range []string{"memory.current", "memory.max", "memory.stat", "cpu.stat", "pids.current", "cgroup.procs"} {
		_ = os.Remove(filepath.Join(c.dir, f))
	}
	if err := c.remove(); err != nil {
		t.Fatal(err)
	}
	if err := c.remove(); err != nil {
		t.Fatal("second remove:", err)
	}
	if _, err := newCgroup(root, "relative", 1); err == nil {
		t.Fatal("relative cgroup accepted")
	}
	if _, err := newCgroup(root, "/a/../../etc", 1); err == nil {
		t.Fatal("escaping cgroup accepted")
	}
}
