package agent

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// In-place resize (pods/resize): the agent allocates a container's new
// CPU and memory when the node can hold them (else the resize is pending,
// Infeasible), then applies them to its running container through the
// engine (docker update), or restarts it where its resize policy says so.

const (
	// minShares is the kernel's least CPU weight, kubelet's for a
	// container without a CPU request
	minShares = 2
	// minNanoCPUs is the least CPU quota the kernel takes: 1ms of every
	// 100ms period (kubelet's MinQuotaPeriod)
	minNanoCPUs = 10_000_000
)

// cgroupResources is a container's resources as cgroup limits, as kubelet
// sets them: the CPU limit as a quota, the CPU request as a weight, the
// memory limit without swap.
func cgroupResources(r corev1.ResourceRequirements) Resources {
	out := Resources{CPUShares: minShares}
	if q, ok := r.Limits[corev1.ResourceCPU]; ok && !q.IsZero() {
		out.NanoCPUs = max(q.MilliValue()*1_000_000, minNanoCPUs)
	}
	cpu, ok := r.Requests[corev1.ResourceCPU]
	if !ok {
		cpu = r.Limits[corev1.ResourceCPU]
	}
	out.CPUShares = max(cpu.MilliValue()*1024/1000, minShares)
	if q, ok := r.Limits[corev1.ResourceMemory]; ok && !q.IsZero() {
		out.Memory = q.Value()
		out.MemorySwap = out.Memory
	}
	return out
}

// resizeState is how a pod's resize stands: pending (the node can't
// hold it), or an error applying it.
type resizeState struct {
	pending, failed string
}

// resizable is the pod's containers that are resized in place: its
// containers and sidecars.
func resizable(p *corev1.Pod) []*corev1.Container {
	var out []*corev1.Container
	for i := range p.Spec.InitContainers {
		if isSidecar(&p.Spec.InitContainers[i]) {
			out = append(out, &p.Spec.InitContainers[i])
		}
	}
	for i := range p.Spec.Containers {
		out = append(out, &p.Spec.Containers[i])
	}
	return out
}

// allocated is the resources c's runs get: those allocated to it, else
// (the first time) its spec's, which are then.
func (w *worker) allocated(c *corev1.Container) corev1.ResourceRequirements {
	if a, ok := w.alloc[c.Name]; ok {
		return a
	}
	a := *c.Resources.DeepCopy()
	w.alloc[c.Name] = a
	return a
}

// allocate takes the pod's resized resources, if the node can hold them.
func (w *worker) allocate(p *corev1.Pod) {
	w.resize = resizeState{}
	changed := false
	for _, c := range resizable(p) {
		if !sameResources(w.allocated(c), c.Resources) {
			changed = true
		}
	}
	if !changed {
		return
	}
	if w.vm {
		w.resize.pending = "in-place resize of a micro-VM pod isn't supported"
		return
	}
	if msg := infeasible(p, w.a.allocatable()); msg != "" {
		w.resize.pending = msg
		return
	}
	for _, c := range resizable(p) {
		w.alloc[c.Name] = *c.Resources.DeepCopy()
	}
}

// infeasible says why the node can never hold the pod's requests, if it
// can't.
func infeasible(p *corev1.Pod, node corev1.ResourceList) string {
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		capacity, ok := node[name]
		if !ok {
			continue
		}
		var sum resource.Quantity
		for _, c := range resizable(p) {
			sum.Add(c.Resources.Requests[name])
		}
		if sum.Cmp(capacity) > 0 {
			return fmt.Sprintf("Node didn't have enough capacity: %s, requested: %d, capacity: %d", name, quantityValue(name, sum), quantityValue(name, capacity))
		}
	}
	return ""
}

func quantityValue(name corev1.ResourceName, q resource.Quantity) int64 {
	if name == corev1.ResourceCPU {
		return q.MilliValue()
	}
	return q.Value()
}

// actuate applies the allocated resources to the running containers that
// don't have them yet: in place, or by a restart where the container's
// resize policy asks for one.
func (w *worker) actuate(ctx context.Context, p *corev1.Pod) error {
	w.allocate(p)
	for _, c := range resizable(p) {
		runs, init := w.main, false
		if isSidecar(c) && findInit(p, c.Name) {
			runs, init = w.inits, true
		}
		r := runs[c.Name]
		if r == nil || !r.state.Running {
			continue
		}
		want := w.allocated(c)
		if r.applied != nil && sameResources(*r.applied, want) {
			continue
		}
		if r.applied != nil && restartsOnResize(c, *r.applied, want) {
			if err := w.restartForResize(ctx, p, c, runs, r, init); err != nil {
				return err
			}
			continue
		}
		if err := w.a.engine.Update(ctx, r.id, cgroupResources(want)); err != nil {
			w.resize.failed = fmt.Sprintf("container %s: %v", c.Name, err)
			continue
		}
		applied := *want.DeepCopy()
		r.applied = &applied
	}
	return nil
}

// restartForResize stops c's run and starts the next one, with its new
// resources.
func (w *worker) restartForResize(ctx context.Context, p *corev1.Pod, c *corev1.Container, runs map[string]*run, r *run, init bool) error {
	w.a.logf("pod %s/%s: container %s: resized; restarting it, as its resize policy says", p.Namespace, p.Name, c.Name)
	w.containerEvent(p, c, init, corev1.EventTypeNormal, reasonKilling, "Container %s resize requires restart", c.Name)
	if err := w.a.engine.Stop(ctx, r.id, w.preStop(ctx, p, c.Name, r.id, init, w.a.grace(p))); err != nil && !isNotFound(err) {
		return fmt.Errorf("stop %s to resize it: %w", c.Name, err)
	}
	st, err := w.a.engine.Inspect(ctx, r.id)
	if err == nil {
		st.Message = r.state.Message
		r.state = st
	}
	return w.start(ctx, p, c, runs, r.attempt+1, init)
}

// findInit is whether name is one of p's init containers.
func findInit(p *corev1.Pod, name string) bool {
	for i := range p.Spec.InitContainers {
		if p.Spec.InitContainers[i].Name == name {
			return true
		}
	}
	return false
}

// restartsOnResize is whether going from was to now restarts c: a resource
// that changed whose resize policy is RestartContainer.
func restartsOnResize(c *corev1.Container, was, now corev1.ResourceRequirements) bool {
	for _, rp := range c.ResizePolicy {
		if rp.RestartPolicy != corev1.RestartContainer {
			continue
		}
		if !sameQuantity(was.Requests, now.Requests, rp.ResourceName) || !sameQuantity(was.Limits, now.Limits, rp.ResourceName) {
			return true
		}
	}
	return false
}

// sameResources is whether a and b ask for the same CPU and memory.
func sameResources(a, b corev1.ResourceRequirements) bool {
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if !sameQuantity(a.Requests, b.Requests, name) || !sameQuantity(a.Limits, b.Limits, name) {
			return false
		}
	}
	return true
}

func sameQuantity(a, b corev1.ResourceList, name corev1.ResourceName) bool {
	qa, oka := a[name]
	qb, okb := b[name]
	return oka == okb && qa.Cmp(qb) == 0
}

// resizeConditions are the pod's resize conditions, kubelet's: pending
// while the node can't take it, in progress while it isn't applied.
func (w *worker) resizeConditions(p *corev1.Pod) []corev1.PodCondition {
	var out []corev1.PodCondition
	if w.resize.pending != "" {
		out = append(out, corev1.PodCondition{Type: corev1.PodResizePending, Status: corev1.ConditionTrue,
			Reason: corev1.PodReasonInfeasible, Message: w.resize.pending})
	}
	if w.resize.failed != "" {
		out = append(out, corev1.PodCondition{Type: corev1.PodResizeInProgress, Status: corev1.ConditionTrue,
			Reason: corev1.PodReasonError, Message: w.resize.failed})
	} else if w.resizing(p) {
		out = append(out, corev1.PodCondition{Type: corev1.PodResizeInProgress, Status: corev1.ConditionTrue})
	}
	return out
}

// resizing is whether a running container doesn't have its allocated
// resources yet.
func (w *worker) resizing(p *corev1.Pod) bool {
	for _, c := range resizable(p) {
		r := w.main[c.Name]
		if isSidecar(c) && findInit(p, c.Name) {
			r = w.inits[c.Name]
		}
		a, ok := w.alloc[c.Name]
		if r != nil && r.state.Running && ok && (r.applied == nil || !sameResources(*r.applied, a)) {
			return true
		}
	}
	return false
}

// statusResources sets cs's allocated resources (the requests) and, while
// it runs, the resources its container has.
func (w *worker) statusResources(cs *corev1.ContainerStatus, c *corev1.Container, r *run) {
	a, ok := w.alloc[c.Name]
	if !ok {
		a = c.Resources
	}
	if len(a.Requests) > 0 {
		cs.AllocatedResources = a.Requests.DeepCopy()
	}
	if r != nil && r.state.Running && r.applied != nil {
		cs.Resources = r.applied.DeepCopy()
	}
}
