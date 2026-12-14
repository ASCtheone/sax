package shim

import (
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/vmm"
)

func res(memMiB int64, quota int64) *specs.LinuxResources {
	r := &specs.LinuxResources{}
	if memMiB > 0 {
		l := memMiB << 20
		r.Memory = &specs.LinuxMemory{Limit: &l}
	}
	if quota > 0 {
		per := uint64(100000)
		r.CPU = &specs.LinuxCPU{Quota: &quota, Period: &per}
	}
	return r
}

func TestSizeVM(t *testing.T) {
	base := vmm.Config{CPUs: 2, MemoryMiB: 1024}
	c := sizeVM(base, &specs.Spec{Linux: &specs.Linux{Resources: res(64, 150000)}})
	if c.CPUs != 2 || c.MemoryMiB != minMemoryMiB {
		t.Fatalf("%+v", c)
	}
	if c := sizeVM(base, &specs.Spec{}); c != base {
		t.Fatalf("%+v", c)
	}
	if c := sizeVM(base, &specs.Spec{Linux: &specs.Linux{}}); c != base {
		t.Fatalf("%+v", c)
	}
}

func TestResizeTo(t *testing.T) {
	boot := vmm.Config{CPUs: 2, MaxCPUs: 8, MemoryMiB: 512, MaxMemoryMiB: 4096}
	for _, tc := range []struct {
		r          *specs.LinuxResources
		cpus, memo int
	}{
		{res(1000, 400000), 4, 1024},    // 512 + 488 rounded up to 512
		{res(256, 0), 0, 512},           // never below boot memory
		{res(100000, 3200000), 8, 4096}, // capped at the max
		{res(0, 0), 0, 0},
		{nil, 0, 0},
	} {
		cpus, mem := resizeTo(boot, tc.r)
		if cpus != tc.cpus || mem != tc.memo {
			t.Errorf("%+v: got %d cpus %d MiB, want %d %d", tc.r, cpus, mem, tc.cpus, tc.memo)
		}
	}
}
