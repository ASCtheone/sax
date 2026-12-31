package controller

import (
	"sort"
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
type requests struct {
	cpu, memory int64
	// other are extended resources (a node's micro-VMs, devices), by name
	other map[corev1.ResourceName]int64
}

// extended is whether name is an extended resource: neither CPU nor
// memory nor one of the node's own (pods, storage, huge pages).
func extended(name corev1.ResourceName) bool {
	switch name {
	case corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourcePods, corev1.ResourceEphemeralStorage, corev1.ResourceStorage:
		return false
	}
	return !strings.HasPrefix(string(name), corev1.ResourceHugePagesPrefix)
}

// add adds what a container (or the pod's overhead) asks: its requests,
// or its limits where it asks nothing; with max instead of a sum (for
// init containers, which run one at a time).
func (r *requests) add(asked, limits corev1.ResourceList, max_ bool) {
	merge := func(cur, v int64) int64 {
		if max_ {
			return max(cur, v)
		}
		return cur + v
	}
	names := map[corev1.ResourceName]bool{}
	for n := range asked {
		names[n] = true
	}
	for n := range limits {
		names[n] = true
	}
	for n := range names {
		q, ok := asked[n]
		if !ok {
			q = limits[n]
		}
		switch {
		case n == corev1.ResourceCPU:
			r.cpu = merge(r.cpu, q.MilliValue())
		case n == corev1.ResourceMemory:
			r.memory = merge(r.memory, q.Value())
		case extended(n):
			if r.other == nil {
				r.other = map[corev1.ResourceName]int64{}
			}
			r.other[n] = merge(r.other[n], q.Value())
		}
	}
}

// podRequests is what p asks of a node: its containers' requests, or
// its init containers' if one asks more, and its overhead.
func podRequests(p *corev1.Pod) requests {
	var main, initMax requests
	for i := range p.Spec.Containers {
		c := &p.Spec.Containers[i]
		main.add(c.Resources.Requests, c.Resources.Limits, false)
	}
	for i := range p.Spec.InitContainers {
		c := &p.Spec.InitContainers[i]
		initMax.add(c.Resources.Requests, c.Resources.Limits, true)
	}
	r := requests{cpu: max(main.cpu, initMax.cpu), memory: max(main.memory, initMax.memory)}
	for _, src := range []map[corev1.ResourceName]int64{main.other, initMax.other} {
		for n, v := range src {
			if r.other == nil {
				r.other = map[corev1.ResourceName]int64{}
			}
			r.other[n] = max(r.other[n], v)
		}
	}
	r.add(p.Spec.Overhead, nil, false)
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
		for n, v := range r.other {
			if u.other == nil {
				u.other = map[corev1.ResourceName]int64{}
			}
			u.other[n] += v
		}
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
	names := make([]string, 0, len(need.other))
	for name := range need.other {
		names = append(names, string(name))
	}
	sort.Strings(names)
	for _, name := range names {
		rn := corev1.ResourceName(name)
		if need.other[rn] == 0 {
			continue
		}
		q, ok := n.Status.Allocatable[rn]
		if !ok {
			q = n.Status.Capacity[rn]
		}
		if have.other[rn]+need.other[rn] > q.Value() {
			short = append(short, "Insufficient "+name)
		}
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
	need := scoringRequests(p)
	var have requests
	for _, o := range on {
		r := scoringRequests(o)
		have.cpu += r.cpu
		have.memory += r.memory
	}
	share := func(total, taken int64) int64 {
		if total <= 0 {
			return 100
		}
		return max(0, (total-taken)*100/total)
	}
	c.free = share(cpu, have.cpu+need.cpu) + share(mem, have.memory+need.memory)
	return c
}

// What the scheduler counts, when it scores nodes, for a container that
// asks no CPU or memory: Kubernetes' defaults, so pods that ask nothing
// spread over the nodes instead of all landing on the first.
const (
	defaultScoringCPU    = 100       // millicores
	defaultScoringMemory = 200 << 20 // bytes
)

// scoringRequests is p's CPU and memory for scoring: as podRequests, with
// defaultScoringCPU and defaultScoringMemory for what a container leaves
// out (as Kubernetes' non-zero requests).
func scoringRequests(p *corev1.Pod) requests {
	one := func(c *corev1.Container) requests {
		var r requests
		r.add(c.Resources.Requests, c.Resources.Limits, false)
		if !asks(c, corev1.ResourceCPU) {
			r.cpu = defaultScoringCPU
		}
		if !asks(c, corev1.ResourceMemory) {
			r.memory = defaultScoringMemory
		}
		return r
	}
	var main, initMax requests
	for i := range p.Spec.Containers {
		r := one(&p.Spec.Containers[i])
		main.cpu += r.cpu
		main.memory += r.memory
	}
	for i := range p.Spec.InitContainers {
		r := one(&p.Spec.InitContainers[i])
		initMax.cpu = max(initMax.cpu, r.cpu)
		initMax.memory = max(initMax.memory, r.memory)
	}
	r := requests{cpu: max(main.cpu, initMax.cpu), memory: max(main.memory, initMax.memory)}
	r.add(p.Spec.Overhead, nil, false)
	return requests{cpu: r.cpu, memory: r.memory}
}

// asks is whether c sets a request or limit for name.
func asks(c *corev1.Container, name corev1.ResourceName) bool {
	_, req := c.Resources.Requests[name]
	_, lim := c.Resources.Limits[name]
	return req || lim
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
