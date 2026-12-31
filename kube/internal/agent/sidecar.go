package agent

import (
	"context"

	corev1 "k8s.io/api/core/v1"
)

// isSidecar is whether c is a sidecar: an init container that keeps
// running beside the pod's containers (restartPolicy Always).
func isSidecar(c *corev1.Container) bool {
	return c != nil && c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

// sidecarNamed is whether the pod's init container name is a sidecar.
func sidecarNamed(p *corev1.Pod, name string) bool {
	return isSidecar(specContainer(p, name, true))
}

// initDone is whether init container c lets the next one start: it has
// succeeded, or, a sidecar, it runs and has started (its startup probe
// passed).
func initDone(c *corev1.Container, r *run) bool {
	if r == nil {
		return false
	}
	if isSidecar(c) {
		return r.state.Running && (r.probes == nil || r.probes.started)
	}
	return !r.state.Running && !r.state.Created && !r.state.FinishedAt.IsZero() && r.state.ExitCode == 0
}

// restartPolicy is the policy c's runs restart by: a sidecar's own
// (Always), else the pod's.
func restartPolicy(p *corev1.Pod, c *corev1.Container) corev1.RestartPolicy {
	if isSidecar(c) {
		return corev1.RestartPolicyAlways
	}
	return p.Spec.RestartPolicy
}

// stepSidecars keeps the pod's sidecars running, probed and restarted,
// once the init containers are done.
func (w *worker) stepSidecars(ctx context.Context, p *corev1.Pod) error {
	for i := range p.Spec.InitContainers {
		if c := &p.Spec.InitContainers[i]; isSidecar(c) {
			if err := w.stepContainer(ctx, p, c, w.inits, true); err != nil {
				return err
			}
		}
	}
	return nil
}
