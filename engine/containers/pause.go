package containers

import (
	"context"
	"fmt"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/errs"
)

// PauseContainer implements api.ContainerBackend: it freezes every process
// of the container (the cgroup freezer), as dockerd does.
func (m *Manager) PauseContainer(ctx context.Context, ref string) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	switch r.State.Status {
	case container.StatePaused:
		return errs.Conflict(fmt.Sprintf("container %s is already paused", r.ID))
	case container.StateRestarting:
		return errs.Conflict(fmt.Sprintf("Container %s is restarting, wait until the container is running", r.ID))
	}
	task := m.liveTask(r.ID)
	if task == nil {
		return errs.Conflict(fmt.Sprintf("container %s is not running", r.ID))
	}
	if err := task.Pause(ctx); err != nil {
		return fmt.Errorf("pause container: %w", err)
	}
	if err := m.setPaused(r, container.StatePaused, events.ActionPause); err != nil {
		_ = task.Resume(ctx) // the record must not say running while frozen
		return err
	}
	return nil
}

// liveTask is the container's task unless there is none or it is exiting.
func (m *Manager) liveTask(id string) Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rn := m.tasks[id]; rn != nil && !rn.exiting {
		return rn.task
	}
	return nil
}

// thaw resumes a paused container that was just signalled to stop, so it
// can exit gracefully.
func (m *Manager) thaw(ctx context.Context, r Record, task Task) {
	if !m.isPaused(r.ID) {
		return
	}
	if err := task.Resume(ctx); err == nil {
		_ = m.setPaused(r, container.StateRunning, events.ActionUnPause)
	}
}

// UnpauseContainer implements api.ContainerBackend.
func (m *Manager) UnpauseContainer(ctx context.Context, ref string) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	task, _ := m.runningTask(r.ID)
	if r.State.Status != container.StatePaused || task == nil {
		return errs.Conflict(fmt.Sprintf("Container %s is not paused", r.ID))
	}
	if err := task.Resume(ctx); err != nil {
		return fmt.Errorf("unpause container: %w", err)
	}
	return m.setPaused(r, container.StateRunning, events.ActionUnPause)
}

// setPaused records the new status unless the task exited meanwhile (its
// exit already recorded the final state).
func (m *Manager) setPaused(r Record, to container.ContainerState, action events.Action) error {
	moved := false
	if _, err := m.store.Update(r.ID, func(r Record) Record {
		if r.State.Status == container.StateRunning || r.State.Status == container.StatePaused {
			r.State.Status, moved = to, true
		}
		return r
	}); err != nil {
		return err
	}
	if moved {
		m.emit(r, action, nil)
	}
	return nil
}

// isPaused reports whether the container's processes are frozen.
func (m *Manager) isPaused(id string) bool {
	r, err := m.store.Get(id)
	return err == nil && r.State.Status == container.StatePaused
}

// pausedConflict is dockerd's answer to an exec in a paused container.
func pausedConflict(id string) error {
	return errs.Conflict(fmt.Sprintf("Container %s is paused, unpause the container before exec", id))
}

// isUp: the container has a task (running, paused) or is about to get one
// again (restarting). docker ps without -a lists exactly these.
func isUp(s container.ContainerState) bool {
	return s == container.StateRunning || s == container.StatePaused || s == container.StateRestarting
}
