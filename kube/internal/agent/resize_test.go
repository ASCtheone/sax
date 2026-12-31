package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func reqs(kv ...string) corev1.ResourceRequirements {
	var r corev1.ResourceRequirements
	for i := 0; i+1 < len(kv); i += 2 {
		k, v := kv[i], kv[i+1]
		list := &r.Requests
		if k[0] == '+' { // a limit
			list, k = &r.Limits, k[1:]
		}
		if *list == nil {
			*list = corev1.ResourceList{}
		}
		(*list)[corev1.ResourceName(k)] = resource.MustParse(v)
	}
	return r
}

func TestCgroupResources(t *testing.T) {
	tests := []struct {
		name string
		r    corev1.ResourceRequirements
		want Resources
	}{
		{"none", reqs(), Resources{CPUShares: 2}},
		{"requests", reqs("cpu", "20m", "memory", "35Mi"), Resources{CPUShares: 20}},
		{"tiny limit", reqs("cpu", "1m", "+cpu", "5m"), Resources{CPUShares: 2, NanoCPUs: 10_000_000}},
		{"limits", reqs("cpu", "250m", "+cpu", "500m", "+memory", "64Mi"),
			Resources{CPUShares: 256, NanoCPUs: 500_000_000, Memory: 64 << 20, MemorySwap: 64 << 20}},
		{"limit only", reqs("+cpu", "1"), Resources{CPUShares: 1024, NanoCPUs: 1_000_000_000}},
	}
	for _, tt := range tests {
		if got := cgroupResources(tt.r); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestResizeHelpers(t *testing.T) {
	a, b := reqs("cpu", "20m", "+memory", "45Mi"), reqs("cpu", "0.02", "+memory", "45Mi")
	if !sameResources(a, b) || sameResources(a, reqs("cpu", "20m")) || sameResources(a, reqs("cpu", "25m", "+memory", "45Mi")) {
		t.Error("sameResources")
	}
	c := &corev1.Container{ResizePolicy: []corev1.ContainerResizePolicy{{ResourceName: corev1.ResourceMemory, RestartPolicy: corev1.RestartContainer},
		{ResourceName: corev1.ResourceCPU, RestartPolicy: corev1.NotRequired}}}
	if restartsOnResize(c, a, reqs("cpu", "30m", "+memory", "45Mi")) || !restartsOnResize(c, a, reqs("cpu", "20m", "+memory", "50Mi")) {
		t.Error("restartsOnResize")
	}
	p := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a", Resources: reqs("cpu", "3", "memory", "1Gi")},
		{Name: "b", Resources: reqs("cpu", "2")}}}}
	node := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")}
	if got := infeasible(p, node); got != "Node didn't have enough capacity: cpu, requested: 5000, capacity: 4000" {
		t.Errorf("infeasible %q", got)
	}
	p.Spec.Containers[1].Resources = reqs("memory", "8Gi")
	if got := infeasible(p, node); got != "Node didn't have enough capacity: memory, requested: 9663676416, capacity: 8589934592" {
		t.Errorf("infeasible %q", got)
	}
	p.Spec.Containers[0].Resources = reqs()
	if got := infeasible(p, node); got != "" {
		t.Errorf("feasible %q", got)
	}
}

// resizePod patches the pod's first container's resources through
// pods/resize.
func (e *env) resizePod(name string, r corev1.ResourceRequirements) {
	e.t.Helper()
	patch := fmt.Sprintf(`{"spec":{"containers":[{"name":"c0","resources":%s}]}}`, mustJSON(e.t, r))
	if _, err := e.client.CoreV1().Pods("default").Patch(e.ctx, name, types.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{}, "resize"); err != nil {
		e.t.Fatal(err)
	}
}

// resized waits until the pod's first container status has resources r,
// with restarts, and no resize condition.
func resized(r corev1.ResourceRequirements, restarts int32) func(p *corev1.Pod) error {
	return func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		switch {
		case p.Status.ObservedGeneration != p.Generation:
			return fmt.Errorf("generation %d observed %d", p.Generation, p.Status.ObservedGeneration)
		case len(cs) != 1 || cs[0].Resources == nil || !sameResources(*cs[0].Resources, r) || cs[0].State.Running == nil:
			return fmt.Errorf("status %+v", cs)
		case cs[0].RestartCount != restarts:
			return fmt.Errorf("restarts %d", cs[0].RestartCount)
		case !sameResources(corev1.ResourceRequirements{Requests: cs[0].AllocatedResources}, corev1.ResourceRequirements{Requests: r.Requests}):
			return fmt.Errorf("allocated %v", cs[0].AllocatedResources)
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodResizePending || c.Type == corev1.PodResizeInProgress {
				return fmt.Errorf("condition %+v", c)
			}
		}
		return ready(p)
	}
}

// A resize changes the running container's cgroup limits in place.
func TestResizeInPlace(t *testing.T) {
	e := start(t)
	p := simple("rs", "app")
	orig := reqs("cpu", "20m", "memory", "35Mi", "+cpu", "30m", "+memory", "45Mi")
	p.Spec.Containers[0].Resources = orig
	e.create(p)
	e.waitPod("rs", "running", resized(orig, 0))
	if got := e.engine.running("c0"); len(got) != 1 || got[0].NanoCPUs != 30_000_000 || got[0].CPUShares != 20 || got[0].Memory != 45<<20 {
		t.Fatalf("created %+v", got)
	}
	bigger := reqs("cpu", "25m", "memory", "40Mi", "+cpu", "35m", "+memory", "50Mi")
	e.resizePod("rs", bigger)
	e.waitPod("rs", "resized", resized(bigger, 0))
	if got := e.engine.running("c0"); len(got) != 1 || got[0].NanoCPUs != 35_000_000 || got[0].CPUShares != 25 || got[0].Memory != 50<<20 || got[0].MemorySwap != 50<<20 {
		t.Fatalf("updated %+v", got)
	}
}

// A container whose resize policy says so restarts with its new limits.
func TestResizeRestart(t *testing.T) {
	e := start(t)
	p := simple("rr", "app")
	orig := reqs("cpu", "20m", "memory", "45Mi", "+memory", "45Mi")
	p.Spec.Containers[0].Resources = orig
	p.Spec.Containers[0].ResizePolicy = []corev1.ContainerResizePolicy{{ResourceName: corev1.ResourceMemory, RestartPolicy: corev1.RestartContainer}}
	e.create(p)
	e.waitPod("rr", "running", resized(orig, 0))
	cpuOnly := reqs("cpu", "25m", "memory", "45Mi", "+memory", "45Mi")
	e.resizePod("rr", cpuOnly)
	e.waitPod("rr", "cpu resized in place", resized(cpuOnly, 0))
	more := reqs("cpu", "25m", "memory", "45Mi", "+memory", "60Mi")
	e.resizePod("rr", more)
	e.waitPod("rr", "restarted with more memory", resized(more, 1))
	if got := e.engine.running("c0"); len(got) != 1 || got[0].Memory != 60<<20 {
		t.Fatalf("running %+v", got)
	}
}

// A resize the node can't hold is pending, Infeasible; one the engine
// refuses is in progress, with its error, until it takes.
func TestResizeInfeasibleAndFailing(t *testing.T) {
	e := start(t)
	p := simple("ri", "app")
	orig := reqs("cpu", "20m")
	p.Spec.Containers[0].Resources = orig
	e.create(p)
	e.waitPod("ri", "running", resized(orig, 0))
	e.resizePod("ri", reqs("cpu", "100"))
	e.waitPod("ri", "pending", func(p *corev1.Pod) error {
		if c := findCondition(p, corev1.PodResizePending); c == nil || c.Reason != corev1.PodReasonInfeasible || c.Status != corev1.ConditionTrue {
			return fmt.Errorf("conditions %+v", p.Status.Conditions)
		}
		if got := p.Status.ContainerStatuses[0].AllocatedResources[corev1.ResourceCPU]; got.String() != "20m" {
			return fmt.Errorf("allocated %s", got.String())
		}
		return nil
	})
	e.engine.mu.Lock()
	e.engine.updateErr = errors.New("cgroup on fire")
	e.engine.mu.Unlock()
	e.resizePod("ri", reqs("cpu", "40m"))
	e.waitPod("ri", "failing", func(p *corev1.Pod) error {
		if c := findCondition(p, corev1.PodResizeInProgress); c == nil || c.Reason != corev1.PodReasonError || c.Message != "container c0: cgroup on fire" {
			return fmt.Errorf("conditions %+v", p.Status.Conditions)
		}
		if findCondition(p, corev1.PodResizePending) != nil {
			return errors.New("still pending")
		}
		return nil
	})
	e.engine.mu.Lock()
	e.engine.updateErr = nil
	e.engine.mu.Unlock()
	e.waitPod("ri", "resized", resized(reqs("cpu", "40m"), 0))
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func findCondition(p *corev1.Pod, t corev1.PodConditionType) *corev1.PodCondition {
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == t {
			return &p.Status.Conditions[i]
		}
	}
	return nil
}
