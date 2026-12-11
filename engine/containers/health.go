package containers

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/errs"
)

// dockerd's health check defaults and limits.
const (
	defaultProbeInterval = 30 * time.Second
	defaultProbeTimeout  = 30 * time.Second
	defaultStartInterval = 5 * time.Second
	defaultProbeRetries  = 3
	healthLogLen         = 5    // results kept in State.Health.Log
	healthOutputMax      = 4096 // bytes of a probe's output kept
)

// mergeHealth is the container's health check over the image's, field
// by field, as dockerd merges them.
func mergeHealth(img, user *container.HealthConfig) *container.HealthConfig {
	if img == nil {
		return user
	}
	if user == nil {
		hc := *img
		hc.Test = slices.Clone(img.Test)
		return &hc
	}
	hc := *user
	if len(hc.Test) == 0 {
		hc.Test = slices.Clone(img.Test)
	}
	if hc.Interval == 0 {
		hc.Interval = img.Interval
	}
	if hc.Timeout == 0 {
		hc.Timeout = img.Timeout
	}
	if hc.StartPeriod == 0 {
		hc.StartPeriod = img.StartPeriod
	}
	if hc.StartInterval == 0 {
		hc.StartInterval = img.StartInterval
	}
	if hc.Retries == 0 {
		hc.Retries = img.Retries
	}
	return &hc
}

// validateHealth checks a create's health check as dockerd does.
func validateHealth(hc *container.HealthConfig) error {
	if hc == nil {
		return nil
	}
	for _, d := range []struct {
		name string
		v    time.Duration
	}{{"Interval", hc.Interval}, {"Timeout", hc.Timeout}, {"StartPeriod", hc.StartPeriod}, {"StartInterval", hc.StartInterval}} {
		if d.v != 0 && d.v < container.MinimumDuration {
			return errs.Invalid(fmt.Sprintf("%s in Healthcheck cannot be less than %s", d.name, container.MinimumDuration))
		}
	}
	if hc.Retries < 0 {
		return errs.Invalid("Retries in Healthcheck cannot be negative")
	}
	return nil
}

// probeCmd is what cfg's health check runs, nil without one (no test,
// NONE, or an unknown kind).
func probeCmd(cfg container.Config) []string {
	hc := cfg.Healthcheck
	if hc == nil || len(hc.Test) < 2 {
		return nil
	}
	switch hc.Test[0] {
	case "CMD":
		return slices.Clone(hc.Test[1:])
	case "CMD-SHELL":
		shell := cfg.Shell
		if len(shell) == 0 {
			shell = []string{"/bin/sh", "-c"}
		}
		return append(slices.Clone(shell), hc.Test[1:]...)
	}
	return nil
}

func durOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// startingHealth is the health a starting container gets: starting, with
// the earlier results kept, as dockerd does; nil without a check.
func startingHealth(r Record) *container.Health {
	if probeCmd(r.Config) == nil {
		return nil
	}
	h := &container.Health{Status: container.Starting}
	if r.State.Health != nil {
		h.Log = slices.Clone(r.State.Health.Log)
	}
	return h
}

// stoppedHealth is the health a stopped container shows: unhealthy, as
// dockerd reports it once the monitor ends.
func stoppedHealth(h *container.Health) *container.Health {
	if h == nil {
		return nil
	}
	return &container.Health{Status: container.Unhealthy, FailingStreak: h.FailingStreak, Log: slices.Clone(h.Log)}
}

// startHealthLocked starts rn's health monitor (with m.mu held).
func (m *Manager) startHealthLocked(r Record, rn *running) {
	cmd := probeCmd(r.Config)
	if cmd == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	rn.stopHealth = cancel
	go m.monitorHealth(ctx, r, rn, cmd)
}

// monitorHealth probes until ctx ends: every StartInterval while starting
// within the start period, else every Interval.
func (m *Manager) monitorHealth(ctx context.Context, r Record, rn *running, cmd []string) {
	hc := *r.Config.Healthcheck
	for {
		t := time.NewTimer(m.probeDelay(r.ID, hc, r.State.StartedAt))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if m.isPaused(r.ID) { // an exec would hang; dockerd skips too
			continue
		}
		res := m.probe(ctx, r, cmd, durOr(hc.Timeout, defaultProbeTimeout))
		if ctx.Err() != nil {
			return
		}
		if m.isPaused(r.ID) { // paused while it ran: the timeout says nothing
			continue
		}
		m.recordHealth(r.ID, rn, hc, res, r.State.StartedAt)
	}
}

func (m *Manager) probeDelay(id string, hc container.HealthConfig, startedAt time.Time) time.Duration {
	r, err := m.store.Get(id)
	if err == nil && r.State.Health != nil && r.State.Health.Status == container.Starting &&
		m.now().Sub(startedAt) < hc.StartPeriod {
		return durOr(hc.StartInterval, defaultStartInterval)
	}
	return durOr(hc.Interval, defaultProbeInterval)
}

// probe runs one check in the container; a probe that cannot run or
// outlasts timeout fails with exit code -1, as in dockerd.
func (m *Manager) probe(ctx context.Context, r Record, cmd []string, timeout time.Duration) *container.HealthcheckResult {
	res := &container.HealthcheckResult{Start: m.now()}
	out := &cappedBuffer{max: healthOutputMax}
	spec := ExecSpec{Args: cmd, User: r.Config.User}
	task, err := m.rt.Exec(ctx, r.ID, newID(), spec, StdIO{Stdout: out, Stderr: out})
	if err != nil {
		res.ExitCode, res.Output, res.End = -1, err.Error(), m.now()
		return res
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case ex := <-task.Exited():
		res.ExitCode, res.Output = ex.Code, out.String()
	case <-t.C:
		killProbe(ctx, task)
		res.ExitCode, res.Output = -1, fmt.Sprintf("Health check exceeded timeout (%s)", timeout)
	case <-ctx.Done():
		killProbe(ctx, task)
		res.ExitCode = -1
	}
	res.End = m.now()
	return res
}

// probeKillGrace bounds the wait for a killed probe, so a probe stuck in
// the kernel cannot hold the monitor forever.
const probeKillGrace = 10 * time.Second

// killProbe kills a probe and waits for it, as dockerd does, so probes
// that die slowly do not pile up.
func killProbe(ctx context.Context, task Task) {
	_ = task.Signal(context.WithoutCancel(ctx), syscall.SIGKILL)
	t := time.NewTimer(probeKillGrace)
	defer t.Stop()
	select {
	case <-task.Exited():
	case <-t.C:
	}
}

// recordHealth applies a probe result with dockerd's rules: success is
// healthy; failures count (except while starting within the start
// period) and Retries of them in a row are unhealthy. A change of status
// is a health_status event.
func (m *Manager) recordHealth(id string, rn *running, hc container.HealthConfig, res *container.HealthcheckResult, startedAt time.Time) {
	retries := hc.Retries
	if retries <= 0 {
		retries = defaultProbeRetries
	}
	var from, to container.HealthStatus
	m.mu.Lock()
	if m.tasks[id] != rn || rn.exiting { // the run it probed is over
		m.mu.Unlock()
		return
	}
	r, err := m.store.Update(id, func(r Record) Record {
		h := &container.Health{Status: container.Starting}
		if r.State.Health != nil {
			h.Status, h.FailingStreak = r.State.Health.Status, r.State.Health.FailingStreak
			h.Log = slices.Clone(r.State.Health.Log)
		}
		from = h.Status
		switch {
		case res.ExitCode == 0:
			h.Status, h.FailingStreak = container.Healthy, 0
		case h.Status == container.Starting && res.Start.Sub(startedAt) < hc.StartPeriod:
			// still starting: failures do not count yet
		default:
			h.FailingStreak++
			if h.FailingStreak >= retries {
				h.Status = container.Unhealthy
			}
		}
		h.Log = append(h.Log, res)
		if len(h.Log) > healthLogLen {
			h.Log = h.Log[len(h.Log)-healthLogLen:]
		}
		to = h.Status
		r.State.Health = h
		return r
	})
	if err == nil && from != to { // under mu: never after the run's die
		m.emit(r, events.Action(string(events.ActionHealthStatus)+": "+string(to)), nil)
	}
	m.mu.Unlock()
}

// healthSuffix is what ps adds to a running container's status.
func healthSuffix(h *container.Health) string {
	if h == nil {
		return ""
	}
	switch h.Status {
	case container.Starting:
		return " (health: starting)"
	case container.Healthy, container.Unhealthy:
		return " (" + string(h.Status) + ")"
	}
	return ""
}

// cappedBuffer keeps the first max bytes written to it, from both of a
// probe's streams, and marks a cut with "..." as dockerd does.
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.max - b.buf.Len()
	if len(p) > room {
		b.truncated = true
	}
	if room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + "..."
	}
	return b.buf.String()
}

// healthStatus is what the health filter matches: none without a check.
func healthStatus(r Record) container.HealthStatus {
	if r.State.Health == nil {
		return container.NoHealthcheck
	}
	return r.State.Health.Status
}
