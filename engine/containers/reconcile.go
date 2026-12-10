package containers

import (
	"context"

	"github.com/moby/moby/api/types/container"
)

// reconcile adopts tasks that outlived the engine and settles containers
// whose task vanished (a machine restart).
func (m *Manager) reconcile(ctx context.Context) {
	for _, r := range m.store.List() {
		switch r.State.Status {
		case container.StateRunning:
			m.readopt(ctx, r)
		case container.StateRemoving, container.StateDead:
			_ = m.removeLocked(ctx, r)
		case container.StateExited:
			if r.HostConfig.AutoRemove {
				_ = m.autoRemoveLocked(ctx, r)
			}
		}
	}
}

func (m *Manager) readopt(ctx context.Context, r Record) {
	log, err := openLog(m.logPath(r.ID))
	if err == nil {
		rn := &running{log: log, out: log.stream("stdout"), err: log.stream("stderr")}
		task, terr := m.rt.Reattach(ctx, r.ID, m.streams(r, rn))
		if terr == nil {
			rn.task = task
			m.mu.Lock()
			m.tasks[r.ID] = rn
			m.mu.Unlock()
			m.republish(r)
			go m.watch(r.ID, rn)
			return
		}
		_ = log.Close()
	}
	m.teardownNetwork(r.ID)
	_, _ = m.store.Update(r.ID, func(r Record) Record {
		r.State.Status, r.State.Pid, r.State.ExitCode, r.State.FinishedAt = container.StateExited, 0, lostExitCode, m.now().UTC()
		return r
	})
	if r.HostConfig.AutoRemove {
		_ = m.autoRemoveLocked(ctx, r)
	}
}
