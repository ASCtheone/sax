package containers

import (
	"context"
	"log"

	"github.com/moby/moby/api/types/container"
)

// reconcile adopts tasks that outlived the engine and settles containers
// whose task vanished (a machine restart). It returns the containers
// their restart policy starts now.
func (m *Manager) reconcile(ctx context.Context) []string {
	var boot []string
	for _, r := range m.store.List() {
		switch r.State.Status {
		case container.StateRunning, container.StatePaused:
			if !m.readopt(ctx, r) && shouldRestart(r, lostExitCode) {
				boot = append(boot, r.ID)
			}
		case container.StateRemoving, container.StateDead:
			_ = m.removeLocked(ctx, r)
		case container.StateRestarting: // the engine stopped during a backoff
			if r, err := m.store.Update(r.ID, func(r Record) Record { r.State.Status = container.StateExited; return r }); err == nil && restartOnBoot(r) {
				boot = append(boot, r.ID)
			}
		case container.StateExited:
			if r.HostConfig.AutoRemove {
				_ = m.autoRemoveLocked(ctx, r)
			} else if restartOnBoot(r) {
				boot = append(boot, r.ID)
			}
		}
	}
	return boot
}

// restartOnBoot is dockerd's rule for a stopped container when the daemon
// starts: always restarts even after a manual stop, unless-stopped only
// without one, on-failure after a failure (its count starts anew).
func restartOnBoot(r Record) bool {
	switch r.HostConfig.RestartPolicy.Name {
	case container.RestartPolicyAlways:
		return true
	case container.RestartPolicyUnlessStopped:
		return !r.ManualStop
	case container.RestartPolicyOnFailure: // dockerd's ShouldRestart with a fresh count
		return r.State.ExitCode != 0 && !r.ManualStop
	}
	return false
}

// bootStart starts the containers reconcile chose, once networks are
// adopted; each start is an ordinary user start.
func (m *Manager) bootStart(ids []string) {
	for _, id := range m.bootOrder(ids) {
		r, unlock, err := m.locked(id)
		if err != nil {
			continue
		}
		if !m.isRunning(id) {
			if r, err = m.userStart(r); err == nil {
				err = m.startLocked(context.Background(), r)
			}
			if err != nil {
				log.Printf("container %s: start on boot: %v", id[:12], err)
			}
		}
		unlock()
	}
}

// bootOrder puts containers that join another's PID or network namespace
// last, so their targets run by the time they start.
func (m *Manager) bootOrder(ids []string) []string {
	var first, joiners []string
	for _, id := range ids {
		r, err := m.store.Get(id)
		if err == nil && (r.HostConfig.PidMode.IsContainer() || modeOf(r.HostConfig) == modeContainer) {
			joiners = append(joiners, id)
			continue
		}
		first = append(first, id)
	}
	return append(first, joiners...)
}

// readopt reattaches r's task; false means it is gone and r exited.
func (m *Manager) readopt(ctx context.Context, r Record) bool {
	log, err := openLog(m.logPath(r.ID))
	if err == nil {
		rn := &running{log: log, out: log.stream("stdout"), err: log.stream("stderr")}
		task, terr := m.rt.Reattach(ctx, r.ID, m.streams(r, rn))
		if terr == nil {
			rn.task = task
			m.mu.Lock()
			m.tasks[r.ID] = rn
			if r.State.Health == nil { // started by an engine without health checks
				if h := startingHealth(r); h != nil {
					r, _ = m.store.Update(r.ID, func(r Record) Record { r.State.Health = h; return r })
				}
			}
			m.startHealthLocked(r, rn)
			m.mu.Unlock()
			m.republish(r)
			go m.watch(r.ID, rn)
			return true
		}
		_ = log.Close()
	}
	m.teardownNetwork(r.ID)
	_, _ = m.store.Update(r.ID, func(r Record) Record {
		r.State.Status, r.State.Pid, r.State.ExitCode, r.State.FinishedAt = container.StateExited, 0, lostExitCode, m.now().UTC()
		r.State.Health = stoppedHealth(r.State.Health)
		return r
	})
	if r.HostConfig.AutoRemove {
		_ = m.autoRemoveLocked(ctx, r)
	}
	return false
}
