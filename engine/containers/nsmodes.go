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
// (its pid now) before each start. The target's process stays pinned by a
// pidfd: if it is still alive once the container started, the path named
// it throughout and no later process took its number. The caller checks
// alive after the start and calls release.
func (m *Manager) joinPID(ctx context.Context, r Record) (alive func() bool, release func(), err error) {
	alive, release = func() bool { return true }, func() {}
	if !r.HostConfig.PidMode.IsContainer() {
		return alive, release, nil
	}
	target, err := m.store.Get(r.HostConfig.PidMode.Container())
	if err != nil {
		return nil, nil, err
	}
	task := m.liveTask(target.ID)
	if task == nil {
		return nil, nil, errs.Conflict("cannot join PID of a non running container: " + target.ID)
	}
	alive, release, err = m.pinPID(task.Pid())
	if err != nil {
		return nil, nil, errs.Conflict("cannot join PID of a non running container: " + target.ID)
	}
	if err := m.rt.SetPIDNamespace(ctx, r.ID, "/proc/"+strconv.Itoa(task.Pid())+"/ns/pid"); err != nil {
		release()
		return nil, nil, fmt.Errorf("join PID namespace: %w", err)
	}
	return alive, release, nil
}
