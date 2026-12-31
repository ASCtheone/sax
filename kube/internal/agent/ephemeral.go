package agent

import (
	"context"

	corev1 "k8s.io/api/core/v1"
)

// ephemeralLabel marks a pod's ephemeral containers' runs.
const ephemeralLabel = "k.sax.dev/ephemeral"

// ephemeralContainers are the pod's ephemeral containers, as containers.
func ephemeralContainers(p *corev1.Pod) []corev1.Container {
	out := make([]corev1.Container, 0, len(p.Spec.EphemeralContainers))
	for _, ec := range p.Spec.EphemeralContainers {
		out = append(out, corev1.Container(ec.EphemeralContainerCommon))
	}
	return out
}

// isEphemeral is whether name is one of the pod's ephemeral containers.
func isEphemeral(p *corev1.Pod, name string) bool {
	for _, ec := range p.Spec.EphemeralContainers {
		if ec.Name == name {
			return true
		}
	}
	return false
}

// stepEphemeral starts the ephemeral containers that haven't run: each
// runs once, in the pod's sandbox, and is never restarted.
func (w *worker) stepEphemeral(ctx context.Context, p *corev1.Pod) error {
	cs := ephemeralContainers(p)
	for i := range cs {
		c := &cs[i]
		r := w.eph[c.Name]
		switch {
		case r != nil && r.state.Created:
			if err := w.a.engine.Start(ctx, r.id); err != nil {
				return err
			}
		case r != nil:
		case w.a.now().Before(w.backoff[c.Name]): // its image pull failed
		default:
			if err := w.start(ctx, p, c, w.eph, 0, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// ephemeralStatuses are the ephemeral containers' statuses: never ready,
// terminated once they have exited.
func (w *worker) ephemeralStatuses(p *corev1.Pod) []corev1.ContainerStatus {
	var out []corev1.ContainerStatus
	cs := ephemeralContainers(p)
	for i := range cs {
		r := w.eph[cs[i].Name]
		st := w.containerStatus(p, &cs[i], r, false)
		st.Ready = false
		if r != nil && !r.state.Running && !r.state.Created {
			st.State = corev1.ContainerState{Terminated: terminated(&r.state)}
		}
		out = append(out, st)
	}
	return out
}
