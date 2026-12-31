package controller

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A runtime class goes by its handler: test-handler (runc) runs anywhere,
// one whose handler is saxvm only where a node offers it.
func TestSchedulerRuntimeHandlers(t *testing.T) {
	c := newCluster(t)
	c.node("vm", map[string]string{RuntimeLabelPrefix + "saxvm": "true"}, "")
	c.node("plain", map[string]string{"kind": "plain"}, "")
	for name, handler := range map[string]string{"preconfigured": "test-handler", "fast": "saxvm"} {
		if _, err := c.client.NodeV1().RuntimeClasses().Create(c.ctx, &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Handler: handler}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	c.run("one")
	pre, fast := "preconfigured", "fast"
	c.create(podWith("pre", func(p *corev1.Pod) {
		p.Spec.RuntimeClassName = &pre
		p.Spec.NodeSelector = map[string]string{"kind": "plain"}
	}))
	c.create(podWith("fast", func(p *corev1.Pod) { p.Spec.RuntimeClassName = &fast }))
	c.create(podWith("fast2", func(p *corev1.Pod) {
		p.Spec.RuntimeClassName = &fast
		p.Spec.NodeSelector = map[string]string{"kind": "plain"}
	}))
	c.eventually("placed by handler", func() (bool, string) {
		where, why := c.placement("pre", "fast", "fast2")
		return where["pre"] == "plain" && where["fast"] == "vm" && where["fast2"] == "" &&
			strings.Contains(why["fast2"], "didn't offer runtime class fast"), fmt.Sprint(where, why)
	})
}

func podWith(name string, edit func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i"}}}}
	if edit != nil {
		edit(p)
	}
	return p
}

func cpu(q string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(q)}}
}

// placement is where each pod went ("" unscheduled), and why for those
// that didn't.
func (c *cluster) placement(names ...string) (map[string]string, map[string]string) {
	where, why := map[string]string{}, map[string]string{}
	for _, n := range names {
		p, err := c.client.CoreV1().Pods("default").Get(c.ctx, n, metav1.GetOptions{})
		if err != nil {
			c.t.Fatal(err)
		}
		where[n] = p.Spec.NodeName
		for _, cond := range p.Status.Conditions {
			if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
				why[n] = cond.Message
			}
		}
	}
	return where, why
}

func (c *cluster) create(p *corev1.Pod) {
	c.t.Helper()
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, p, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func TestSchedulerSpreadsAndFits(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	// no nodes: it waits, saying so
	c.create(podWith("early", nil))
	c.eventually("no nodes", func() (bool, string) {
		_, why := c.placement("early")
		return why["early"] == "no nodes available to schedule pods", fmt.Sprint(why)
	})
	c.node("a", nil, "1")
	c.node("b", nil, "1")
	c.eventually("scheduled once there are nodes", func() (bool, string) {
		where, _ := c.placement("early")
		return where["early"] != "", fmt.Sprint(where)
	})
	// a deployment's pods spread over the nodes
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, newDeployment("web", 4, "i"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("spread", func() (bool, string) {
		count := map[string]int{}
		for _, p := range c.pods("default", map[string]string{"app": "web"}) {
			count[p.Spec.NodeName]++
		}
		return count["a"] == 2 && count["b"] == 2, fmt.Sprint(count)
	})
	// CPU: 600m fits once per node, the third fits nowhere
	for _, n := range []string{"big1", "big2", "big3"} {
		c.create(podWith(n, func(p *corev1.Pod) { p.Spec.Containers[0].Resources = cpu("600m") }))
	}
	c.eventually("cpu", func() (bool, string) {
		where, why := c.placement("big1", "big2", "big3")
		placed := map[string]bool{}
		for _, n := range where {
			placed[n] = true
		}
		var waiting []string
		for _, w := range why {
			waiting = append(waiting, w)
		}
		return placed["a"] && placed["b"] && placed[""] && len(waiting) == 1 && waiting[0] == "0/2 nodes are available: 2 Insufficient cpu.",
			fmt.Sprint(where, why)
	})
	// deleting one frees room for the one waiting
	where, _ := c.placement("big1", "big2", "big3")
	var gone, waiting string
	for n, node := range where {
		if node == "" {
			waiting = n
		} else if gone == "" {
			gone = n
		}
	}
	if err := c.client.CoreV1().Pods("default").Delete(c.ctx, gone, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("room made", func() (bool, string) {
		where, _ := c.placement(waiting)
		return where[waiting] != "", fmt.Sprint(where)
	})
}

func TestSchedulerFilters(t *testing.T) {
	c := newCluster(t)
	c.node("plain", nil, "")
	c.node("vm", map[string]string{RuntimeLabelPrefix + "saxvm": "true", "disk": "ssd"}, "")
	c.node("tainted", nil, "", corev1.Taint{Key: "gpu", Value: "yes", Effect: corev1.TaintEffectNoSchedule})
	// room for one micro-VM on vm
	vm, err := c.client.CoreV1().Nodes().Get(c.ctx, "vm", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	vm.Status.Capacity = corev1.ResourceList{"k.sax.dev/micro-vm": resource.MustParse("1")}
	if _, err := c.client.CoreV1().Nodes().UpdateStatus(c.ctx, vm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.client.NodeV1().RuntimeClasses().Create(c.ctx, &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "kata"}, Handler: "kata"}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.run("one")
	saxvm := "saxvm"
	c.create(podWith("micro", func(p *corev1.Pod) { p.Spec.RuntimeClassName = &saxvm }))
	c.eventually("the micro-VM placed", func() (bool, string) {
		where, why := c.placement("micro")
		return where["micro"] == "vm", fmt.Sprint(where, why)
	})
	c.create(podWith("micro2", func(p *corev1.Pod) { p.Spec.RuntimeClassName = &saxvm }))
	c.create(podWith("ssd", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"disk": "ssd"} }))
	c.create(podWith("gpu", func(p *corev1.Pod) {
		p.Spec.Tolerations = []corev1.Toleration{{Key: "gpu", Operator: corev1.TolerationOpEqual, Value: "yes", Effect: corev1.TaintEffectNoSchedule}}
		p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{PreferredDuringSchedulingIgnoredDuringExecution: []corev1.PreferredSchedulingTerm{{
			Weight: 10, Preference: corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"tainted"}}}}}}}}
	}))
	other := "kata"
	c.create(podWith("nowhere", func(p *corev1.Pod) { p.Spec.RuntimeClassName = &other }))
	c.create(podWith("port1", func(p *corev1.Pod) {
		p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 80, HostPort: 8080, Protocol: corev1.ProtocolTCP}}
		p.Spec.NodeSelector = map[string]string{"disk": "ssd"}
	}))
	c.create(podWith("port2", func(p *corev1.Pod) {
		p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 80, HostPort: 8080, Protocol: corev1.ProtocolTCP}}
		p.Spec.NodeSelector = map[string]string{"disk": "ssd"}
	}))
	c.eventually("placed", func() (bool, string) {
		where, why := c.placement("micro", "micro2", "ssd", "gpu", "nowhere", "port1", "port2")
		ports := where["port1"] + "," + where["port2"]
		ok := where["micro"] == "vm" && where["ssd"] == "vm" && where["gpu"] == "tainted" && where["nowhere"] == "" &&
			strings.Contains(why["nowhere"], "1 node(s) had untolerated taint {gpu: yes}") &&
			strings.Contains(why["nowhere"], "2 node(s) didn't offer runtime class kata") &&
			where["micro2"] == "" && strings.Contains(why["micro2"], "Insufficient k.sax.dev/micro-vm") &&
			(ports == "vm," || ports == ",vm")
		return ok, fmt.Sprint(where, why)
	})
	_, why := c.placement("port1", "port2")
	for _, w := range why {
		if !strings.Contains(w, "didn't have free ports") {
			t.Errorf("port conflict: %q", w)
		}
	}
	// an unready or cordoned node takes nothing
	n, err := c.client.CoreV1().Nodes().Get(c.ctx, "plain", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n.Spec.Unschedulable = true
	if _, err := c.client.CoreV1().Nodes().Update(c.ctx, n, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.create(podWith("late", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "x"} }))
	c.eventually("why not", func() (bool, string) {
		_, why := c.placement("late")
		return strings.Contains(why["late"], "1 node(s) were unschedulable"), fmt.Sprint(why)
	})
}

func TestRequestsAndScores(t *testing.T) {
	q := resource.MustParse
	p := podWith("p", func(p *corev1.Pod) {
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: q("300m"), corev1.ResourceMemory: q("64Mi")}}})
		p.Spec.Containers[0].Resources = cpu("200m")
		p.Spec.InitContainers = []corev1.Container{{Resources: cpu("900m")}}
		p.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: q("50m"), corev1.ResourceMemory: q("1Mi"), "example.com/vm": q("1")}
		p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{"example.com/gpu": q("2")}
		p.Spec.InitContainers[0].Resources.Requests = corev1.ResourceList{"example.com/gpu": q("3"), corev1.ResourceCPU: q("900m"),
			corev1.ResourceEphemeralStorage: q("1Gi"), "hugepages-2Mi": q("2Mi")}
	})
	if r := podRequests(p); r.cpu != 950 || r.memory != 65<<20 || r.other["example.com/gpu"] != 3 || r.other["example.com/vm"] != 1 || len(r.other) != 2 {
		t.Fatalf("requests %+v", r)
	}
	gpus := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{"example.com/gpu": q("4"), "example.com/vm": q("1")}}}
	if why := fits(p, gpus, nil); why != "" {
		t.Fatalf("fits %q", why)
	}
	if why := fits(p, gpus, []*corev1.Pod{p}); why != "Insufficient example.com/gpu, Insufficient example.com/vm" {
		t.Fatalf("fits twice %q", why)
	}
	n := &corev1.Node{Status: corev1.NodeStatus{Capacity: corev1.ResourceList{corev1.ResourcePods: q("1"), corev1.ResourceMemory: q("64Mi")}}}
	if why := fits(p, n, []*corev1.Pod{podWith("x", nil)}); why != "Too many pods, Insufficient memory, Insufficient example.com/gpu, Insufficient example.com/vm" {
		t.Fatalf("fits %q", why)
	}
	if c, m, pods := allocatable(&corev1.Node{}); c != 0 || m != 0 || pods != defaultMaxPods {
		t.Fatalf("empty node %d %d %d", c, m, pods)
	}
	soft := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "soft"}, Spec: corev1.NodeSpec{Taints: []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectPreferNoSchedule}}}}
	hard := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"}}
	if s := score(p, soft, nil); s.avoided != 1 || s.free != 200 {
		t.Fatalf("soft %+v", s)
	}
	if compareCandidates(score(p, hard, nil), score(p, soft, nil)) >= 0 {
		t.Fatal("a soft taint doesn't count")
	}
	if compareCandidates(candidate{node: hard, free: 10}, candidate{node: soft, free: 20}) <= 0 {
		t.Fatal("least allocated")
	}
	if compareCandidates(candidate{node: hard}, candidate{node: soft}) >= 0 {
		t.Fatal("by name")
	}
	if !strings.HasPrefix(unschedulableMessage(3, map[string]int{"x": 1, "y": 2}), "0/3 nodes are available: 1 x, 2 y.") {
		t.Fatal("message")
	}
}

// Pods that ask nothing count as asking Kubernetes' defaults when nodes
// are scored, so they spread: the busier node ranks below the empty one.
func TestScoringRequests(t *testing.T) {
	q := resource.MustParse
	empty := podWith("e", nil)
	if r := scoringRequests(empty); r.cpu != defaultScoringCPU || r.memory != defaultScoringMemory {
		t.Fatalf("nothing asked: %+v", r)
	}
	p := podWith("p", func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources = cpu("300m")
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: q("1Gi")}}})
		p.Spec.InitContainers = []corev1.Container{{Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: q("0")}}}}
		p.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: q("10m")}
	})
	// CPU: 300m, the second container's default 100m and the overhead;
	// memory: the first's default 200Mi and 1Gi (the init container's
	// default is less)
	if r := scoringRequests(p); r.cpu != 410 || r.memory != 200<<20+1<<30 {
		t.Fatalf("mixed: %+v", r)
	}
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: q("2"), corev1.ResourceMemory: q("4Gi")}}}
	}
	busy, idle := score(empty, node("a"), []*corev1.Pod{podWith("x", nil)}), score(empty, node("b"), nil)
	if compareCandidates(idle, busy) >= 0 {
		t.Fatalf("pods asking nothing pile up: idle %+v, busy %+v", idle, busy)
	}
}
