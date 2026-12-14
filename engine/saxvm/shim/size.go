package shim

import (
	"fmt"

	"github.com/containerd/errdefs"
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

// resizeTo is what a running VM sized as boot becomes for res: CPUs up to
// MaxCPUs, memory from its boot size (boot memory can't be unplugged) up to
// MaxMemoryMiB, in whole hotplug units. Zero leaves one unchanged. What
// the VM can't do is an error, not a silent no-op.
func resizeTo(boot vmm.Config, res *specs.LinuxResources) (cpus, memoryMiB int, err error) {
	cpus, mem := limits(res)
	if boot.NoCPUHotplug && cpus != 0 && cpus != boot.CPUs {
		return 0, 0, fmt.Errorf("%w: %d CPUs: on arm64 a VM keeps the %d CPUs it booted with (Cloud Hypervisor hot-adds CPUs only through ACPI, which an arm64 guest doesn't get); its memory can still grow", errdefs.ErrInvalidArgument, cpus, boot.CPUs)
	}
	if maxCPUs := max(boot.MaxCPUs, boot.CPUs); cpus > maxCPUs {
		return 0, 0, fmt.Errorf("%w: %d CPUs: the VM can grow to %d (max_cpus in %s)", errdefs.ErrInvalidArgument, cpus, maxCPUs, vmm.ConfigPath)
	}
	if mem == 0 {
		return cpus, 0, nil
	}
	if mem < boot.MemoryMiB {
		return 0, 0, fmt.Errorf("%w: %d MiB: a VM's memory can't go below the %d MiB it booted with", errdefs.ErrInvalidArgument, mem, boot.MemoryMiB)
	}
	extra := (mem - boot.MemoryMiB + hotplugMiB - 1) / hotplugMiB * hotplugMiB
	room := max(boot.MaxMemoryMiB-boot.MemoryMiB, 0) / hotplugMiB * hotplugMiB
	if extra > room {
		return 0, 0, fmt.Errorf("%w: %d MiB: the VM can grow to %d MiB (max_memory_mib in %s)", errdefs.ErrInvalidArgument, mem, boot.MemoryMiB+room, vmm.ConfigPath)
	}
	return cpus, boot.MemoryMiB + extra, nil
}
