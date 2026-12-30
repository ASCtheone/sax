package controller

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"

	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
)

// defaultMaxPods is a node's pod limit when it doesn't report one.
const defaultMaxPods = 110

// requests is what a pod asks of a node: millicores and bytes. A
// container's request defaults to its limit; init containers run before
// the rest, so a pod needs the larger of the two phases; plus its
// overhead.
type requests struct{ cpu, memory int64 }

func podRequests(p *corev1.Pod) requests {
	need := func(c *corev1.Container, name corev1.ResourceName) resource.Quantity {
		if q, ok := c.Resources.Requests[name]; ok {
			return q
		}
		return c.Resources.Limits[name]
	}
	var main, initMax requests
	for i := range p.Spec.Containers {
		cpu, mem := need(&p.Spec.Containers[i], corev1.ResourceCPU), need(&p.Spec.Containers[i], corev1.ResourceMemory)
		main.cpu += cpu.MilliValue()
		main.memory += mem.Value()
	}
	for i := range p.Spec.InitContainers {
		cpu, mem := need(&p.Spec.InitContainers[i], corev1.ResourceCPU), need(&p.Spec.InitContainers[i], corev1.ResourceMemory)
		initMax.cpu = max(initMax.cpu, cpu.MilliValue())
		initMax.memory = max(initMax.memory, mem.Value())
	}
	r := requests{cpu: max(main.cpu, initMax.cpu), memory: max(main.memory, initMax.memory)}
	if q, ok := p.Spec.Overhead[corev1.ResourceCPU]; ok {
		r.cpu += q.MilliValue()
	}
	if q, ok := p.Spec.Overhead[corev1.ResourceMemory]; ok {
		r.memory += q.Value()
	}
	return r
}

// allocatable is what a node offers pods: its allocatable, else its
// capacity; the pod count defaults to defaultMaxPods.
func allocatable(n *corev1.Node) (cpu, memory, pods int64) {
	get := func(name corev1.ResourceName) (resource.Quantity, bool) {
		if q, ok := n.Status.Allocatable[name]; ok {
			return q, true
		}
		q, ok := n.Status.Capacity[name]
		return q, ok
	}
	if q, ok := get(corev1.ResourceCPU); ok {
		cpu = q.MilliValue()
	}
	if q, ok := get(corev1.ResourceMemory); ok {
		memory = q.Value()
	}
	pods = defaultMaxPods
	if q, ok := get(corev1.ResourcePods); ok {
		pods = q.Value()
	}
	return cpu, memory, pods
}

func used(on []*corev1.Pod) requests {
	var u requests
	for _, o := range on {
		r := podRequests(o)
		u.cpu += r.cpu
		u.memory += r.memory
	}
	return u
}

// fits is why p's requests don't fit on n beside on, "" if they do. A
// node that reports no CPU or memory isn't limited by it.
func fits(p *corev1.Pod, n *corev1.Node, on []*corev1.Pod) string {
	cpu, mem, pods := allocatable(n)
	need, have := podRequests(p), used(on)
	var short []string
	if int64(len(on))+1 > pods {
		short = append(short, "Too many pods")
	}
	if cpu > 0 && need.cpu > 0 && have.cpu+need.cpu > cpu {
		short = append(short, "Insufficient cpu")
	}
	if mem > 0 && need.memory > 0 && have.memory+need.memory > mem {
		short = append(short, "Insufficient memory")
	}
	return strings.Join(short, ", ")
}

// candidate is a node p fits on, with what ranks it.
type candidate struct {
	node *corev1.Node
	// siblings: pods on it with p's controller (fewer first: spread)
	siblings int
	// avoided: PreferNoSchedule taints p doesn't tolerate (fewer first)
	avoided int
	// preferred: p's preferred node affinity's weight (more first)
	preferred int64
	// free: the share of CPU and memory left after p, 0–200 (more first)
	free int64
}

func score(p *corev1.Pod, n *corev1.Node, on []*corev1.Pod) candidate {
	c := candidate{node: n}
	if ref := metav1.GetControllerOfNoCopy(p); ref != nil {
		for _, o := range on {
			if r := metav1.GetControllerOfNoCopy(o); r != nil && r.UID == ref.UID {
				c.siblings++
			}
		}
	}
	for i := range n.Spec.Taints {
		t := &n.Spec.Taints[i]
		if t.Effect == corev1.TaintEffectPreferNoSchedule && !corev1helpers.TolerationsTolerateTaint(klog.Background(), p.Spec.Tolerations, t, false) {
			c.avoided++
		}
	}
	if a := p.Spec.Affinity; a != nil && a.NodeAffinity != nil {
		if terms, err := nodeaffinity.NewPreferredSchedulingTerms(a.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution); err == nil {
			c.preferred = terms.Score(n)
		}
	}
	cpu, mem, _ := allocatable(n)
	need, have := podRequests(p), used(on)
	share := func(total, taken int64) int64 {
		if total <= 0 {
			return 100
		}
		return max(0, (total-taken)*100/total)
	}
	c.free = share(cpu, have.cpu+need.cpu) + share(mem, have.memory+need.memory)
	return c
}

// compareCandidates ranks the best node first: spread, then untolerated
// soft taints, then preferred affinity, then the least allocated, then by
// name, for a stable choice.
func compareCandidates(a, b candidate) int {
	switch {
	case a.siblings != b.siblings:
		return a.siblings - b.siblings
	case a.avoided != b.avoided:
		return a.avoided - b.avoided
	case a.preferred != b.preferred:
		return int(b.preferred - a.preferred)
	case a.free != b.free:
		return int(b.free - a.free)
	}
	return strings.Compare(a.node.Name, b.node.Name)
}
