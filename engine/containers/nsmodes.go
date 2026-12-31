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
	if m.runtimes.IsVM(target.HostConfig.Runtime) { // its pid is the VM's, on the machine
		return nil, nil, errs.Invalid(vmJoinError("PID namespace", target.ID))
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

// checkJoins refuses joining a namespace of a container in its own VM:
// what the machine sees of it is the VM's process and network namespace,
// not the container's.
func (m *Manager) checkJoins(hc container.HostConfig) error {
	if m.runtimes.IsVM(hc.Runtime) {
		_, err := m.podSandbox(hc)
		return err
	}
	for _, j := range []struct{ what, ref string }{
		{"PID namespace", pidTarget(hc)},
		{"network namespace", netTarget(hc)},
		{"IPC namespace", ipcTarget(hc)},
	} {
		if j.ref == "" {
			continue
		}
		t, err := m.store.Get(j.ref)
		if err != nil {
			continue // checked where the mode is
		}
		if m.runtimes.IsVM(t.HostConfig.Runtime) {
			return errs.Invalid(vmJoinError(j.what, t.ID))
		}
	}
	return nil
}

func vmJoinError(what, id string) string {
	return fmt.Sprintf("can't join the %s of container %.12s: it runs in its own VM (isolation vm)", what, id)
}

func pidTarget(hc container.HostConfig) string {
	if hc.PidMode.IsContainer() {
		return hc.PidMode.Container()
	}
	return ""
}

func netTarget(hc container.HostConfig) string {
	if hc.NetworkMode.IsContainer() {
		return hc.NetworkMode.ConnectedContainer()
	}
	return ""
}

func ipcTarget(hc container.HostConfig) string {
	if hc.IpcMode.IsContainer() {
		return hc.IpcMode.Container()
	}
	return ""
}
