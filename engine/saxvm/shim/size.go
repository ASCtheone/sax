package shim

import (
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/vmm"
)

const (
	minMemoryMiB = 128
	// hotplugMiB is the unit memory is hotplugged in (virtio-mem)
	hotplugMiB = 128
)

// limits are the CPUs and memory a container's resources ask for; zero
// when they ask for none.
func limits(res *specs.LinuxResources) (cpus, memoryMiB int) {
	if res == nil {
		return 0, 0
	}
	if m := res.Memory; m != nil && m.Limit != nil && *m.Limit > 0 {
		memoryMiB = max(int((*m.Limit+(1<<20)-1)>>20), minMemoryMiB)
	}
	if cpu := res.CPU; cpu != nil && cpu.Quota != nil && *cpu.Quota > 0 && cpu.Period != nil && *cpu.Period > 0 {
		q, per := uint64(*cpu.Quota), *cpu.Period
		cpus = max(int((q+per-1)/per), 1)
	}
	return cpus, memoryMiB
}

// sizeVM gives the VM the container's memory limit and CPU quota.
func sizeVM(c vmm.Config, sp *specs.Spec) vmm.Config {
	if sp.Linux == nil {
		return c
	}
	cpus, mem := limits(sp.Linux.Resources)
	if mem > 0 {
		c.MemoryMiB = mem
	}
	if cpus > 0 {
		c.CPUs = cpus
	}
	return c
}

// resizeTo is what a running VM sized as boot can become for res: CPUs up
// to MaxCPUs, memory from its boot size (boot memory can't be unplugged)
// up to MaxMemoryMiB, in whole hotplug units. Zero leaves one unchanged.
func resizeTo(boot vmm.Config, res *specs.LinuxResources) (cpus, memoryMiB int) {
	cpus, mem := limits(res)
	if cpus > 0 {
		cpus = min(cpus, max(boot.MaxCPUs, boot.CPUs))
	}
	if mem > 0 {
		extra := (max(mem-boot.MemoryMiB, 0) + hotplugMiB - 1) / hotplugMiB * hotplugMiB
		limit := max(boot.MaxMemoryMiB-boot.MemoryMiB, 0) / hotplugMiB * hotplugMiB
		memoryMiB = boot.MemoryMiB + min(extra, limit)
	}
	return cpus, memoryMiB
}
