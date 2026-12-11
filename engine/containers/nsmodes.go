package containers

import (
	"context"
	"fmt"
	"strconv"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// validateNamespaces checks --pid and --cgroupns as dockerd does; a
// container:<ref> PID mode must name an existing container.
func (m *Manager) validateNamespaces(hc container.HostConfig) error {
	if !hc.PidMode.Valid() {
		return errs.Invalid(fmt.Sprintf("invalid --pid: %v", hc.PidMode))
	}
	if !hc.CgroupnsMode.Valid() {
		return errs.Invalid(fmt.Sprintf("invalid --cgroupns: %v", hc.CgroupnsMode))
	}
	if hc.PidMode.IsContainer() {
		if _, err := m.store.Get(hc.PidMode.Container()); err != nil {
			return err
		}
	}
	return nil
}

// joinPID points a container:<ref> PID mode at the target's namespace
// before a start, as dockerd resolves it at each start: the target must
// be running.
func (m *Manager) joinPID(ctx context.Context, r Record) error {
	if !r.HostConfig.PidMode.IsContainer() {
		return nil
	}
	target, err := m.store.Get(r.HostConfig.PidMode.Container())
	if err != nil {
		return err
	}
	task := m.liveTask(target.ID)
	if task == nil {
		return errs.Conflict("cannot join PID of a non running container: " + target.ID)
	}
	if err := m.rt.SetPIDNamespace(ctx, r.ID, "/proc/"+strconv.Itoa(task.Pid())+"/ns/pid"); err != nil {
		return fmt.Errorf("join PID namespace: %w", err)
	}
	return nil
}
