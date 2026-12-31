package agent

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"
)

// Component is the agent's name in its events (source.component and
// reportingController): the kubelet's, which conformance tests look for.
const Component = "kubelet"

// The kubelet's event reasons, as Kubernetes' are.
const (
	reasonPulling           = "Pulling"
	reasonPulled            = "Pulled"
	reasonFailed            = "Failed"
	reasonBackOff           = "BackOff"
	reasonCreated           = "Created"
	reasonStarted           = "Started"
	reasonKilling           = "Killing"
	reasonUnhealthy         = "Unhealthy"
	reasonFailedMount       = "FailedMount"
	reasonNodeReady         = "NodeReady"
	reasonNodeNotReady      = "NodeNotReady"
	reasonStarting          = "Starting"
	reasonFailedCreateSandB = "FailedCreatePodSandBox"
)

// discardEvents drops every event: the agent's until Run starts.
var discardEvents record.EventRecorder = &record.FakeRecorder{}

// recorder records the agent's events (none, before Run).
func (a *Agent) recorder() record.EventRecorder {
	if a.events == nil {
		return discardEvents
	}
	return a.events
}

// startEvents is Options.Events, or a broadcaster writing core/v1 Events
// as the kubelet of NodeName (aggregated and rate-limited by client-go's
// correlator; a full queue drops events, never blocking a pod), until
// the returned stop: after the pods' workers, so that their last events
// (Killing) are written.
func (a *Agent) startEvents(ctx context.Context) (stop func()) {
	if a.opts.Events != nil {
		a.events = a.opts.Events
		return func() {}
	}
	b := record.NewBroadcaster(record.WithContext(context.WithoutCancel(ctx)))
	b.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: a.client.CoreV1().Events("")})
	a.events = b.NewRecorder(scheme.Scheme, corev1.EventSource{Component: Component, Host: a.opts.NodeName})
	return b.Shutdown
}

// containerRef is c of p, as the kubelet's events name it.
func containerRef(p *corev1.Pod, name string, init bool) *corev1.ObjectReference {
	path := "spec.containers{" + name + "}"
	if init {
		path = "spec.initContainers{" + name + "}"
	}
	return &corev1.ObjectReference{Kind: "Pod", APIVersion: "v1", Namespace: p.Namespace, Name: p.Name, UID: p.UID,
		ResourceVersion: p.ResourceVersion, FieldPath: path}
}

// containerEvent records an event about c of p.
func (w *worker) containerEvent(p *corev1.Pod, c *corev1.Container, init bool, eventType, reason, format string, args ...any) {
	w.a.recorder().Eventf(containerRef(p, c.Name, init), eventType, reason, format, args...)
}

// nodeRef is the node, as the kubelet's events name it (its UID is its
// name, as the kubelet's is).
func (a *Agent) nodeRef() *corev1.ObjectReference {
	return &corev1.ObjectReference{Kind: "Node", Name: a.opts.NodeName, UID: types.UID(a.opts.NodeName)}
}

// readyChanged records NodeReady or NodeNotReady when the node's Ready
// condition changes from old (nil: the node is new) to st.
func (a *Agent) readyChanged(old *corev1.NodeStatus, st corev1.NodeStatus) {
	was, is := readyStatus(old), readyStatus(&st)
	if was == is {
		return
	}
	reason := reasonNodeNotReady
	if is == corev1.ConditionTrue {
		reason = reasonNodeReady
	} else if was != corev1.ConditionTrue {
		return
	}
	a.recorder().Eventf(a.nodeRef(), corev1.EventTypeNormal, reason, "Node %s status is now: %s", a.opts.NodeName, reason)
}

func readyStatus(st *corev1.NodeStatus) corev1.ConditionStatus {
	if st == nil {
		return ""
	}
	for _, c := range st.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status
		}
	}
	return ""
}

// pullImage pulls c's image as its pull policy says, recording the
// kubelet's Pulling, Pulled and Failed events.
func (w *worker) pullImage(ctx context.Context, p *corev1.Pod, c *corev1.Container, init bool) error {
	start := w.a.now()
	pulled, err := w.a.ensureImage(ctx, c.Image, c.ImagePullPolicy, func() {
		w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonPulling, "Pulling image %q", c.Image)
	})
	switch {
	case err != nil:
		w.containerEvent(p, c, init, corev1.EventTypeWarning, reasonFailed, "Failed to pull image %q: %v", c.Image, err)
	case pulled:
		took := w.a.now().Sub(start).Round(time.Millisecond)
		w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonPulled, "Successfully pulled image %q in %v", c.Image, took)
	default:
		w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonPulled, "Container image %q already present on machine", c.Image)
	}
	return err
}

// probeFailed is the kubelet's Unhealthy message for a failed probe:
// "Liveness probe failed: ...".
func probeFailed(kind, why string) string {
	return fmt.Sprintf("%s probe failed: %s", kind, why)
}

// failedMount records a FailedMount event for p's volumes, once for each
// new error.
func (w *worker) failedMount(p *corev1.Pod, err error) {
	if msg := err.Error(); msg != w.mountErr {
		w.mountErr = msg
		w.a.recorder().Eventf(p, corev1.EventTypeWarning, reasonFailedMount, "MountVolume.SetUp failed: %s", msg)
	}
}

// killing records the kubelet's Killing event for container name of p,
// if the pod is still there.
func (w *worker) killing(p *corev1.Pod, name string, init bool) {
	if p != nil {
		w.a.recorder().Eventf(containerRef(p, name, init), corev1.EventTypeNormal, reasonKilling, "Stopping container %s", name)
	}
}

// started records the kubelet's node events once it has registered:
// Starting, and NodeReady if the node is.
func (a *Agent) started(old *corev1.NodeStatus, st corev1.NodeStatus) {
	a.recorder().Event(a.nodeRef(), corev1.EventTypeNormal, reasonStarting, "Starting kubelet.")
	a.readyChanged(old, st)
}
