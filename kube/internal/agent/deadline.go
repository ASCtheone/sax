package agent

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// A pod past its activeDeadlineSeconds fails, as kubelet fails it.
const (
	reasonDeadlineExceeded  = "DeadlineExceeded"
	messageDeadlineExceeded = "Pod was active on the node longer than the specified deadline"
)

// pastDeadline is whether the running pod has been active longer than
// its activeDeadlineSeconds, counted from its start time.
func (w *worker) pastDeadline(p *corev1.Pod) bool {
	ads := p.Spec.ActiveDeadlineSeconds
	if ads == nil || w.failed || w.terminal(p) {
		return false
	}
	start := w.started
	if p.Status.StartTime != nil {
		start = p.Status.StartTime.Time
	}
	return !w.a.now().Before(start.Add(time.Duration(*ads) * time.Second))
}

// exceedDeadline fails the pod: its running containers are stopped (with
// their preStop hooks, within its grace period) and run no more.
func (w *worker) exceedDeadline(ctx context.Context, p *corev1.Pod) error {
	w.failed = true
	w.reason, w.message = reasonDeadlineExceeded, messageDeadlineExceeded
	w.a.recorder().Event(p, corev1.EventTypeNormal, reasonDeadlineExceeded, messageDeadlineExceeded)
	grace := w.a.grace(p)
	for i, runs := range []map[string]*run{w.main, w.inits, w.eph} {
		for name, r := range runs {
			if !r.state.Running {
				continue
			}
			w.killing(p, name, i == 1)
			if err := w.a.engine.Stop(ctx, r.id, w.preStop(ctx, p, name, r.id, i == 1, grace)); err != nil && !isNotFound(err) {
				return fmt.Errorf("stop %s: %w", name, err)
			}
		}
	}
	return w.refresh(ctx)
}
