package containers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/errs"
)

// cgroupsOr is the probed cgroups, or for tests every controller.
func cgroupsOr(cg *Cgroups) Cgroups {
	if cg != nil {
		return *cg
	}
	n := runtime.NumCPU()
	return Cgroups{Memory: true, Swap: true, CPU: true, Cpuset: true, Pids: true, IO: true,
		Cpus: fmt.Sprintf("0-%d", n-1), Mems: "0", NumCPU: n}
}

// UpdateContainer implements api.ContainerBackend (docker update) as
// dockerd does: the update is checked, merged into the container's
// limits and restart policy, applied to its spec and running task, then
// saved. A failure leaves the container as it was.
func (m *Manager) UpdateContainer(ctx context.Context, ref string, upd container.UpdateConfig) (container.UpdateResponse, error) {
	res, warns, err := checkResources(upd.Resources, m.cgroups, true)
	resp := container.UpdateResponse{Warnings: append([]string{}, warns...)}
	if err != nil {
		return resp, errs.Invalid(err.Error())
	}
	if err := validateRestart(container.HostConfig{RestartPolicy: upd.RestartPolicy}); err != nil {
		return resp, err
	}
	r, unlock, err := m.locked(ref)
	if err != nil {
		return resp, err
	}
	defer unlock()
	cannot := func(err error) error { return fmt.Errorf("Cannot update container %s: %w", r.ID, err) }
	if s := r.State.Status; s == container.StateRemoving || s == container.StateDead {
		return resp, cannot(errors.New(`container is marked for removal and cannot be "update"`)) // a 500, as dockerd's
	}
	hc, err := mergeUpdate(r.HostConfig, container.UpdateConfig{Resources: res, RestartPolicy: upd.RestartPolicy})
	if err != nil {
		return resp, errs.Conflict(cannot(err).Error())
	}
	lr, err := linuxResources(hc.Resources)
	if err != nil {
		return resp, errs.Invalid(cannot(err).Error())
	}
	if err := m.rt.UpdateResources(ctx, r.ID, lr); err != nil {
		return resp, cannot(err)
	}
	if _, err := m.store.Update(r.ID, func(cur Record) Record { cur.HostConfig = hc; return cur }); err != nil {
		if rerr := m.rt.UpdateResources(context.WithoutCancel(ctx), r.ID, restoreResources(r.HostConfig.Resources, m.cgroups)); rerr != nil {
			log.Printf("container %s: undo resource update: %v", r.ID, rerr)
		}
		return resp, cannot(err)
	}
	m.emit(r, events.ActionUpdate, nil)
	return resp, nil
}

// restoreResources is res for a rollback: an update cannot remove a limit
// by leaving it out, so what res does not set is set to the kernel's
// default (no limit, every CPU, the default weight).
func restoreResources(res container.Resources, cg Cgroups) *specs.LinuxResources {
	lr, _ := linuxResources(res) // devices were resolved at create
	if lr == nil {
		lr = &specs.LinuxResources{}
	}
	unlimited, noQuota, period, shares := int64(-1), int64(-1), uint64(100000), uint64(1024)
	mem := specs.LinuxMemory{}
	if lr.Memory != nil {
		mem = *lr.Memory
	}
	if mem.Limit == nil {
		mem.Limit = &unlimited
	}
	if mem.Swap == nil && cg.Swap {
		mem.Swap = &unlimited
	}
	if mem.Reservation == nil {
		zero := int64(0)
		mem.Reservation = &zero
	}
	cpu := specs.LinuxCPU{}
	if lr.CPU != nil {
		cpu = *lr.CPU
	}
	if cpu.Quota == nil {
		cpu.Quota, cpu.Period = &noQuota, &period
	}
	if cpu.Shares == nil {
		cpu.Shares = &shares
	}
	if cpu.Cpus == "" {
		cpu.Cpus = cg.Cpus
	}
	if cpu.Mems == "" {
		cpu.Mems = cg.Mems
	}
	if lr.Pids == nil {
		lr.Pids = &specs.LinuxPids{Limit: &unlimited}
	}
	lr.Memory, lr.CPU = &mem, &cpu
	return lr
}
