package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Lifecycle hooks' events, as kubelet's.
const (
	reasonFailedPostStartHook = "FailedPostStartHook"
	reasonFailedPreStopHook   = "FailedPreStopHook"
)

// postStartTimeout bounds a postStart hook; kubelet's has none but the
// pod's own, and a hook that never ends would stall the pod's worker.
const postStartTimeout = 2 * time.Minute

// runHook runs a lifecycle handler for container id of a pod at podIP:
// a command in it, an HTTP GET, or a sleep.
func (a *Agent) runHook(ctx context.Context, id string, c *corev1.Container, h *corev1.LifecycleHandler, podIP string) error {
	switch {
	case h.Exec != nil:
		code, err := a.engine.Exec(ctx, id, h.Exec.Command)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("command %q exited with %d", h.Exec.Command, code)
		}
		return nil
	case h.HTTPGet != nil:
		return httpProbe(ctx, h.HTTPGet, c, podIP)
	case h.Sleep != nil:
		select {
		case <-ctx.Done():
			return nil // cut short by the grace period, as kubelet's is
		case <-time.After(time.Duration(h.Sleep.Seconds) * time.Second):
			return nil
		}
	case h.TCPSocket != nil:
		return errors.New("a TCPSocket lifecycle handler is deprecated and not supported")
	}
	return nil
}

// postStart runs c's postStart hook, if it has one, after its run id
// started: an error is the hook's failure (the container is to be
// killed).
func (w *worker) postStart(ctx context.Context, p *corev1.Pod, c *corev1.Container, id string, init bool) error {
	if c.Lifecycle == nil || c.Lifecycle.PostStart == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, postStartTimeout)
	defer cancel()
	err := w.a.runHook(ctx, id, c, c.Lifecycle.PostStart, w.podIP())
	if err != nil {
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailedPostStartHook, "PostStartHook failed: %v", err)
	}
	return err
}

// preStop runs container name's preStop hook, if it has one, before it
// is stopped, within grace; it is the grace left after it.
func (w *worker) preStop(ctx context.Context, p *corev1.Pod, name, id string, init bool, grace time.Duration) time.Duration {
	c := specContainer(p, name, init)
	if c == nil || c.Lifecycle == nil || c.Lifecycle.PreStop == nil || grace <= 0 {
		return grace
	}
	start := w.a.now()
	hctx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	if err := w.a.runHook(hctx, id, c, c.Lifecycle.PreStop, w.podIP()); err != nil && hctx.Err() == nil {
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailedPreStopHook, "PreStopHook failed: %v", err)
	}
	// kubelet gives the container at least 2s more after its hook
	return max(grace-w.a.now().Sub(start), 2*time.Second)
}

// specContainer is p's container (or init container) name; nil if p is
// gone or has none of that name.
func specContainer(p *corev1.Pod, name string, init bool) *corev1.Container {
	if p == nil {
		return nil
	}
	cs := p.Spec.Containers
	if init {
		cs = p.Spec.InitContainers
	}
	for i := range cs {
		if cs[i].Name == name {
			return &cs[i]
		}
	}
	return nil
}
