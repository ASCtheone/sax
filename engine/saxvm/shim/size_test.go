package shim

import (
	"strings"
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
		bad        bool
	}{
		{r: res(1000, 400000), cpus: 4, memo: 1024}, // 512 + 488 rounded up to 512
		{r: res(512, 0), memo: 512},
		{r: res(4096, 800000), cpus: 8, memo: 4096},
		{r: res(256, 0), bad: true},    // below boot memory
		{r: res(5000, 0), bad: true},   // above the max
		{r: res(0, 900000), bad: true}, // 9 CPUs
		{r: res(0, 0)}, {r: nil},
	} {
		cpus, mem, err := resizeTo(boot, tc.r)
		if (err != nil) != tc.bad || cpus != tc.cpus || mem != tc.memo {
			t.Errorf("%+v: got %d cpus %d MiB %v", tc.r, cpus, mem, err)
		}
	}
	if _, _, err := resizeTo(vmm.Config{CPUs: 1, MemoryMiB: 512}, res(1024, 0)); err == nil {
		t.Error("growth with no room accepted")
	}
}

// Without CPU hotplug (arm64: Cloud Hypervisor gives the guest no ACPI), a
// VM keeps the CPUs it booted with; its memory still grows.
func TestResizeToNoCPUHotplug(t *testing.T) {
	boot := vmm.Config{CPUs: 2, MaxCPUs: 8, MemoryMiB: 512, MaxMemoryMiB: 4096, NoCPUHotplug: true}
	if cpus, mem, err := resizeTo(boot, res(1024, 200000)); err != nil || cpus != 2 || mem != 1024 {
		t.Errorf("same CPUs, more memory: %d %d %v", cpus, mem, err)
	}
	_, _, err := resizeTo(boot, res(1024, 400000))
	if err == nil || !strings.Contains(err.Error(), "arm64") {
		t.Errorf("4 CPUs accepted: %v", err)
	}
}
