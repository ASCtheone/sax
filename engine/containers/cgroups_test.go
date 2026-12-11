package containers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProbeCgroups(t *testing.T) {
	root := t.TempDir()
	write := func(rel, s string) {
		t.Helper()
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	self := filepath.Join(t.TempDir(), "cgroup")
	_ = os.WriteFile(self, []byte("0::/\n"), 0o644)
	write("cgroup.controllers", "cpuset cpu io memory hugetlb pids\n")
	write("cpuset.cpus.effective", "0-3\n")
	write("cpuset.mems.effective", "0\n")
	cg := ProbeCgroups(root, self)
	if cg.Swap { // the root group never has memory.swap.max
		t.Fatalf("swap without a child group = %+v", cg)
	}
	if _, err := os.Stat(filepath.Join(root, "sax-probe")); !os.IsNotExist(err) {
		t.Fatal("the probe group was left behind")
	}
	// in the root group, a child group shows what containers get
	write("sax/memory.swap.max", "max\n")
	cg = ProbeCgroups(root, self)
	if !cg.Swap || !cg.Memory || !cg.CPU || !cg.Cpuset || !cg.Pids || !cg.IO || cg.IOWeight || cg.Cpus != "0-3" || cg.Mems != "0" || cg.NumCPU < 1 {
		t.Fatalf("machine = %+v", cg)
	}
	// a daemon in a child group with io.weight (systemd hosts)
	_ = os.WriteFile(self, []byte("0::/system.slice/sax.service\n"), 0o644)
	write("system.slice/sax.service/cgroup.controllers", "cpu memory\n")
	write("system.slice/sax.service/io.weight", "default 100\n")
	cg = ProbeCgroups(root, self)
	if !cg.Memory || !cg.CPU || cg.Pids || cg.IO || !cg.IOWeight || cg.Cpuset || cg.Swap {
		t.Fatalf("child group = %+v", cg)
	}
	// unreadable: nothing is offered, so limits warn and are discarded
	if cg := ProbeCgroups(filepath.Join(root, "missing"), filepath.Join(root, "nope")); cg.Memory || cg.CPU {
		t.Fatalf("missing = %+v", cg)
	}
}
