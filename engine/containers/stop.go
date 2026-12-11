package containers

import (
	"context"
	"fmt"
	"strconv"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// StopContainer implements api.ContainerBackend.
func (m *Manager) StopContainer(ctx context.Context, ref string, o api.StopOptions) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	return m.stopLocked(ctx, r, o)
}

func (m *Manager) stopLocked(ctx context.Context, r Record, o api.StopOptions) error {
	sigName := o.Signal
	if sigName == "" {
		sigName = r.Config.StopSignal
	}
	sig, err := parseSignal(sigName, syscall.SIGTERM)
	if err != nil {
		return err
	}
	task, ev := m.runningTask(r.ID)
	if task == nil {
		if stopped, err := m.stopRestarting(r, sig); stopped || err != nil {
			if err == nil {
				m.emit(r, events.ActionStop, nil)
			}
			return err
		}
		return errs.NotModified("container already stopped")
	}
	timeout := defaultStopTimeout
	if r.Config.StopTimeout != nil {
		timeout = *r.Config.StopTimeout
	}
	if o.Timeout != nil {
		timeout = *o.Timeout
	}
	if err := m.markManualStop(r.ID); err != nil {
		return err
	}
	m.emit(r, events.ActionKill, map[string]string{"signal": strconv.Itoa(int(sig))})
	if err := stopTask(ctx, task, ev, sig, timeout, func() { m.thaw(ctx, r, task) }); err != nil {
		return err
	}
	m.settleStopped(r.ID)
	m.emit(r, events.ActionStop, nil)
	return nil
}

// stopTask sends sig, thaws the task so it can act on it (as dockerd
// does), waits up to timeout seconds (forever if negative), then kills.
func stopTask(ctx context.Context, task Task, ev *event, sig syscall.Signal, timeout int, thaw func()) error {
	if err := task.Signal(ctx, sig); err != nil {
		return killTask(ctx, task, ev)
	}
	thaw()
	var expire <-chan time.Time
	if timeout >= 0 {
		t := time.NewTimer(time.Duration(timeout) * time.Second)
		defer t.Stop()
		expire = t.C
	}
	select {
	case <-ev.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-expire:
	}
	return killTask(ctx, task, ev)
}

func killTask(ctx context.Context, task Task, ev *event) error {
	if err := task.Signal(ctx, syscall.SIGKILL); err != nil {
		select {
		case <-ev.done:
			return nil
		default:
		}
	}
	_ = task.Resume(ctx) // a paused task dies only once thawed; else a no-op
	select {
	case <-ev.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(killWait):
		return fmt.Errorf("container did not exit %s after SIGKILL", killWait)
	}
}

// RestartContainer implements api.ContainerBackend.
func (m *Manager) RestartContainer(ctx context.Context, ref string, o api.StopOptions) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	if err := m.stopLocked(ctx, r, o); err != nil && !errs.IsNotModified(err) {
		return err
	}
	r, err = m.store.Get(r.ID)
	if err != nil {
		return err
	}
	if r, err = m.userStart(r); err != nil {
		return err
	}
	if err := m.startLocked(ctx, r); err != nil {
		return err
	}
	m.emit(r, events.ActionRestart, nil)
	return nil
}

// KillContainer implements api.ContainerBackend.
func (m *Manager) KillContainer(ctx context.Context, ref, signal string) error {
	r, unlock, err := m.locked(ref)
	if err != nil {
		return err
	}
	defer unlock()
	sig, err := parseSignal(signal, syscall.SIGKILL)
	if err != nil {
		return err
	}
	task, ev := m.runningTask(r.ID)
	if task == nil {
		if stopped, err := m.stopRestarting(r, sig); stopped || err != nil {
			return err // a restarting container: its next start is enough to cancel
		}
		return errs.Conflict(fmt.Sprintf("cannot kill container: %s: container %s is not running", ref, r.ID[:12]))
	}
	if err := m.markManualStop(r.ID); err != nil {
		return err
	}
	m.emit(r, events.ActionKill, map[string]string{"signal": strconv.Itoa(int(sig))})
	if sig == syscall.SIGKILL {
		if err := killTask(ctx, task, ev); err != nil {
			return err
		}
		m.settleStopped(r.ID)
		return nil
	}
	if err := task.Signal(ctx, sig); err != nil {
		return fmt.Errorf("signal container: %w", err)
	}
	// dockerd thaws for the stop signal (any signal without one set): the
	// container is meant to exit
	if stop, _ := parseSignal(r.Config.StopSignal, syscall.SIGTERM); r.Config.StopSignal == "" || stop == sig {
		m.thaw(ctx, r, task)
	}
	return nil
}
