package containers

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/errs"
)

// Docker's restart backoff: 100ms, doubling, at most a minute; a run of
// 10s or more starts over.
const (
	restartBackoffMin   = 100 * time.Millisecond
	restartBackoffMax   = time.Minute
	restartBackoffReset = 10 * time.Second
)

// validateRestart checks a create's restart policy as dockerd does.
func validateRestart(hc container.HostConfig) error {
	p := hc.RestartPolicy
	switch p.Name {
	case "", container.RestartPolicyDisabled, container.RestartPolicyAlways, container.RestartPolicyUnlessStopped, container.RestartPolicyOnFailure:
	default:
		return errs.Invalid(fmt.Sprintf("invalid restart policy: unknown policy '%s'; use one of 'no', 'always', 'on-failure', or 'unless-stopped'", p.Name))
	}
	if p.MaximumRetryCount < 0 {
		return errs.Invalid("invalid restart policy: max-retry cannot be negative")
	}
	if p.MaximumRetryCount > 0 && p.Name != container.RestartPolicyOnFailure {
		return errs.Invalid(fmt.Sprintf("invalid restart policy: maximum retry count can only be used with 'on-failure', not with '%s'", p.Name))
	}
	if hc.AutoRemove && p.Name != "" && p.Name != container.RestartPolicyDisabled {
		return errs.Invalid("conflicting options: cannot specify both --restart and --rm")
	}
	return nil
}

// shouldRestart applies r's policy to an exit with code.
func shouldRestart(r Record, code int) bool {
	if r.ManualStop {
		return false
	}
	p := r.HostConfig.RestartPolicy
	switch p.Name {
	case container.RestartPolicyAlways, container.RestartPolicyUnlessStopped:
		return true
	case container.RestartPolicyOnFailure:
		return code != 0 && (p.MaximumRetryCount == 0 || r.RestartCount < p.MaximumRetryCount)
	}
	return false
}

// afterExit follows an exit (or a failed start) of r, recorded as
// restarting when its policy restarts it: the restart, the --rm removal,
// or nothing. ran is how long it ran.
func (m *Manager) afterExit(r Record, ran time.Duration) {
	if r.State.Status == container.StateRestarting {
		m.scheduleRestart(r.ID, ran)
		return
	}
	if r.HostConfig.AutoRemove {
		go m.autoRemove(r.ID)
	}
}

// scheduleRestart starts id, recorded as restarting, again after the
// backoff.
func (m *Manager) scheduleRestart(id string, ran time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.store.Get(id); err != nil { // removed meanwhile (forget runs under mu)
		return
	}
	if p, ok := m.restarts[id]; ok {
		p.timer.Stop()
	}
	delay := restartBackoffMin
	if prev := m.backoff[id]; prev > 0 && ran < restartBackoffReset {
		delay = min(2*prev, restartBackoffMax)
	}
	m.backoff[id] = delay
	p := &pendingRestart{}
	p.timer = time.AfterFunc(delay, func() { m.restartNow(id, p) })
	m.restarts[id] = p
}

// pendingRestart is a scheduled policy restart; its identity tells a
// timer that fired late from the current one.
type pendingRestart struct{ timer *time.Timer }

// claimRestart reports whether p is still id's pending restart, and drops
// it.
func (m *Manager) claimRestart(id string, p *pendingRestart) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.restarts[id] != p {
		return false
	}
	delete(m.restarts, id)
	return true
}

// restartNow is a policy restart: unless the user stopped, started or
// removed the container meanwhile, it counts and starts it.
func (m *Manager) restartNow(id string, p *pendingRestart) {
	r, unlock, err := m.locked(id)
	if err != nil {
		m.claimRestart(id, p)
		return
	}
	defer unlock()
	if !m.claimRestart(id, p) || r.State.Status != container.StateRestarting {
		return // cancelled or superseded while it waited for the lock
	}
	// exited until the start succeeds: a failed policy start gives up, as
	// in dockerd. A user stop that raced the exit also ends it here.
	r, err = m.store.Update(id, func(r Record) Record {
		r.State.Status = container.StateExited
		if !r.ManualStop {
			r.RestartCount++
		}
		return r
	})
	if err != nil || r.ManualStop {
		return
	}
	if err := m.startLocked(context.Background(), r); err != nil && !errs.IsNotModified(err) {
		log.Printf("container %s: restart: %v", id[:12], err)
	}
}

// cancelRestart drops a pending policy restart; it reports whether one
// was pending.
func (m *Manager) cancelRestart(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.restarts[id]
	if ok {
		p.timer.Stop()
		delete(m.restarts, id)
	}
	return ok
}

// stopRestarting ends a restarting container's restarts for a user stop
// or kill with sig (under its op lock): it is exited and manually
// stopped. Like dockerd it publishes kill and die: compose waits for a
// die that is not followed by a restart.
func (m *Manager) stopRestarting(r Record, sig syscall.Signal) (bool, error) {
	if r.State.Status != container.StateRestarting {
		return false, nil
	}
	m.cancelRestart(r.ID)
	r, err := m.store.Update(r.ID, func(r Record) Record {
		r.State.Status, r.ManualStop = container.StateExited, true
		return r
	})
	if err != nil {
		return true, err
	}
	m.emit(r, events.ActionKill, map[string]string{"signal": strconv.Itoa(int(sig))})
	m.emit(r, events.ActionDie, map[string]string{"exitCode": strconv.Itoa(r.State.ExitCode)})
	return true, nil
}

// settleStopped ends a restart a user stop or kill raced with: the task
// exited (and was recorded restarting) before the stop was marked.
func (m *Manager) settleStopped(id string) {
	r, err := m.store.Get(id)
	if err != nil || r.State.Status != container.StateRestarting || !r.ManualStop {
		return
	}
	m.cancelRestart(id)
	_, _ = m.store.Update(id, func(r Record) Record { r.State.Status = container.StateExited; return r })
}

// markManualStop records a user stop or kill before the signal, so the
// exit it causes is not restarted.
func (m *Manager) markManualStop(id string) error {
	_, err := m.store.Update(id, func(r Record) Record { r.ManualStop = true; return r })
	return err
}

// userStart prepares a start the user asked for: restarts begin anew, as
// in dockerd.
func (m *Manager) userStart(r Record) (Record, error) {
	m.cancelRestart(r.ID)
	m.mu.Lock()
	delete(m.backoff, r.ID)
	m.mu.Unlock()
	if !r.ManualStop && r.RestartCount == 0 && r.State.Status != container.StateRestarting {
		return r, nil
	}
	return m.store.Update(r.ID, func(r Record) Record {
		r.ManualStop, r.RestartCount = false, 0
		if r.State.Status == container.StateRestarting {
			r.State.Status = container.StateExited
		}
		return r
	})
}
