package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	nodev1listers "k8s.io/client-go/listers/node/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
)

// RuntimeLabelPrefix marks the runtime handlers a node offers: a node
// with runtime.k.sax.dev/saxvm=true runs pods whose runtime class's
// handler is saxvm. Pods without a runtime class, or whose handler is
// runc (or test-handler, runc as Kubernetes' conformance suite expects
// it), run anywhere.
const RuntimeLabelPrefix = "runtime.k.sax.dev/"

// runcHandler is whether every node runs pods of runtime handler h.
func runcHandler(h string) bool { return h == "runc" || h == "test-handler" }

const (
	nodeIndex = "nodeName"
	// retryUnschedulable is how often a pod that fits nowhere is tried
	// again, besides when nodes or pods change.
	retryUnschedulable = 30 * time.Second
)

// scheduler binds each pending pod (for the default scheduler) to the
// node that fits it best.
type scheduler struct {
	client kubernetes.Interface
	pods   corelisters.PodLister
	nodes  corelisters.NodeLister
	// classes are the runtime classes, for their handlers
	classes nodev1listers.RuntimeClassLister
	byNode  cache.Indexer
	vols    schedulerVolumes

	mu sync.Mutex
	// assumed are pods bound, until the cache sees them bound: they count
	// on their nodes already
	assumed map[types.UID]*corev1.Pod
	// waiting are the pods that fit nowhere, tried again on any change
	waiting map[string]bool
	events  record.EventRecorder
	*loop
}

func newScheduler(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*scheduler, error) {
	pi := f.Core().V1().Pods().Informer()
	if err := pi.AddIndexers(cache.Indexers{nodeIndex: func(obj any) ([]string, error) {
		if p, ok := obj.(*corev1.Pod); ok && p.Spec.NodeName != "" {
			return []string{p.Spec.NodeName}, nil
		}
		return nil, nil
	}}); err != nil {
		return nil, err
	}
	c := &scheduler{client: client, pods: f.Core().V1().Pods().Lister(), nodes: f.Core().V1().Nodes().Lister(),
		classes: f.Node().V1().RuntimeClasses().Lister(),
		byNode:  pi.GetIndexer(), assumed: map[types.UID]*corev1.Pod{}, waiting: map[string]bool{}, events: discard}
	c.loop = newLoop("scheduler", logf, c.sync)
	var err error
	if c.vols, err = newSchedulerVolumes(f, c.retry); err != nil {
		return nil, err
	}
	if _, err := pi.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.podChanged,
		UpdateFunc: func(_, obj any) { c.podChanged(obj) },
		DeleteFunc: func(obj any) {
			if p := object(obj); p != nil {
				c.mu.Lock()
				delete(c.assumed, p.GetUID())
				delete(c.waiting, key(p))
				c.mu.Unlock()
			}
			c.retry() // its resources are free
		},
	}); err != nil {
		return nil, err
	}
	_, err = f.Core().V1().Nodes().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(any) { c.retry() }, UpdateFunc: func(any, any) { c.retry() }, DeleteFunc: func(any) { c.retry() },
	})
	return c, err
}

// pending is whether p waits for this scheduler.
func pending(p *corev1.Pod) bool {
	return p.Spec.NodeName == "" && p.Spec.SchedulerName == corev1.DefaultSchedulerName && active(p)
}

func (c *scheduler) podChanged(obj any) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return
	}
	if p.Spec.NodeName != "" {
		c.mu.Lock()
		delete(c.assumed, p.UID)
		c.mu.Unlock()
		if !active(p) {
			c.retry() // finished: its resources are free
		}
		return
	}
	if pending(p) {
		c.add(p)
	}
}

// retry queues the pods that fit nowhere.
func (c *scheduler) retry() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.waiting {
		c.q.Add(k)
	}
}

func (c *scheduler) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	p, err := c.pods.Pods(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if !pending(p) || c.isAssumed(p.UID) {
		return nil
	}
	nodes, err := c.nodes.List(labels.Everything())
	if err != nil {
		return err
	}
	st := c.vols.state(p)
	var best *corev1.Node
	why := st.why
	if why == "" {
		best, why = c.choose(p, nodes, st)
	}
	if best != nil && len(st.delayed) > 0 {
		// its volumes are made on best first; it is bound there once
		// they are, when the claims' changes bring it back
		c.mu.Lock()
		c.waiting[k] = true
		c.mu.Unlock()
		return c.selectNode(ctx, st.delayed, best.Name)
	}
	if best == nil {
		c.mu.Lock()
		c.waiting[k] = true
		c.mu.Unlock()
		c.q.AddAfter(k, retryUnschedulable)
		return c.unschedulable(ctx, p, why)
	}
	c.mu.Lock()
	delete(c.waiting, k)
	c.mu.Unlock()
	return c.bind(ctx, p, best.Name)
}

func (c *scheduler) isAssumed(uid types.UID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.assumed[uid]
	return ok
}

// bind assigns p to node, and counts it there until the cache does.
func (c *scheduler) bind(ctx context.Context, p *corev1.Pod, node string) error {
	err := c.client.CoreV1().Pods(p.Namespace).Bind(ctx, &corev1.Binding{
		ObjectMeta: metav1.ObjectMeta{Name: p.Name, UID: p.UID},
		Target:     corev1.ObjectReference{Kind: "Node", Name: node},
	}, metav1.CreateOptions{})
	switch {
	case apierrors.IsConflict(err), apierrors.IsNotFound(err): // bound already, or gone
		return nil
	case err != nil:
		return fmt.Errorf("bind to %s: %w", node, err)
	}
	c.events.Eventf(p, corev1.EventTypeNormal, reasonScheduled, "Successfully assigned %s/%s to %s", p.Namespace, p.Name, node)
	bound := p.DeepCopy()
	bound.Spec.NodeName = node
	c.mu.Lock()
	c.assumed[p.UID] = bound
	c.mu.Unlock()
	return nil
}

// unschedulable records why p fits nowhere, in its PodScheduled condition.
func (c *scheduler) unschedulable(ctx context.Context, p *corev1.Pod, why string) error {
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodScheduled && cond.Reason == corev1.PodReasonUnschedulable && cond.Message == why {
			return nil
		}
	}
	c.events.Event(p, corev1.EventTypeWarning, reasonFailedScheduling, why)
	p = p.DeepCopy()
	cond := corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
		Message: why, LastTransitionTime: metav1.Now()}
	p.Status.Conditions = slices.DeleteFunc(p.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == corev1.PodScheduled })
	p.Status.Conditions = append(p.Status.Conditions, cond)
	_, err := c.client.CoreV1().Pods(p.Namespace).UpdateStatus(ctx, p, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil // gone, or changed: it is queued again
	}
	return err
}

// onNode is the pods that count on node: those the cache has there that
// are active, and those assumed there.
func (c *scheduler) onNode(node string) []*corev1.Pod {
	var out []*corev1.Pod
	seen := map[types.UID]bool{}
	items, _ := c.byNode.ByIndex(nodeIndex, node)
	for _, it := range items {
		if p := it.(*corev1.Pod); active(p) {
			out = append(out, p)
			seen[p.UID] = true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.assumed {
		if p.Spec.NodeName == node && !seen[p.UID] {
			out = append(out, p)
		}
	}
	return out
}

// choose is the node that fits p best, or nil and why none does.
func (c *scheduler) choose(p *corev1.Pod, nodes []*corev1.Node, st claimState) (*corev1.Node, string) {
	reasons := map[string]int{}
	var fits []candidate
	handler := c.handlerOf(p)
	for _, n := range nodes {
		on := c.onNode(n.Name)
		why := st.allows(n)
		if why == "" {
			why = filter(p, n, on, handler)
		}
		if why != "" {
			reasons[why]++
			continue
		}
		fits = append(fits, score(p, n, on))
	}
	if len(fits) == 0 {
		return nil, unschedulableMessage(len(nodes), reasons)
	}
	slices.SortStableFunc(fits, compareCandidates)
	return fits[0].node, ""
}

// unschedulableMessage is Kubernetes' "0/N nodes are available: ...".
func unschedulableMessage(n int, reasons map[string]int) string {
	if n == 0 {
		return "no nodes available to schedule pods"
	}
	var parts []string
	for why, count := range reasons {
		parts = append(parts, fmt.Sprintf("%d %s", count, why))
	}
	slices.Sort(parts)
	return fmt.Sprintf("0/%d nodes are available: %s.", n, strings.Join(parts, ", "))
}

// handlerOf is p's runtime handler: its runtime class's (the class's name
// if it isn't known yet), "" without one.
func (c *scheduler) handlerOf(p *corev1.Pod) string {
	rc := p.Spec.RuntimeClassName
	if rc == nil || *rc == "" {
		return ""
	}
	if c.classes != nil {
		if class, err := c.classes.Get(*rc); err == nil {
			return class.Handler
		}
	}
	return *rc
}

// filter is why p can't go on node n (with pods on already), "" if it can;
// handler is p's runtime handler.
func filter(p *corev1.Pod, n *corev1.Node, on []*corev1.Pod, handler string) string {
	switch {
	case n.Spec.Unschedulable && !slices.ContainsFunc(p.Spec.Tolerations, func(t corev1.Toleration) bool {
		return t.ToleratesTaint(klog.Background(), &corev1.Taint{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}, false)
	}):
		return "node(s) were unschedulable"
	case !nodeReady(n):
		return "node(s) were not ready"
	}
	if taint, bad := corev1helpers.FindMatchingUntoleratedTaint(klog.Background(), n.Spec.Taints, p.Spec.Tolerations, func(t *corev1.Taint) bool {
		return t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute
	}, false); bad {
		return fmt.Sprintf("node(s) had untolerated taint {%s: %s}", taint.Key, taint.Value)
	}
	if ok, _ := nodeaffinity.GetRequiredNodeAffinity(p).Match(n); !ok {
		return "node(s) didn't match Pod's node affinity/selector"
	}
	if handler != "" && !runcHandler(handler) && n.Labels[RuntimeLabelPrefix+handler] != "true" {
		return fmt.Sprintf("node(s) didn't offer runtime class %s", *p.Spec.RuntimeClassName)
	}
	if portsTaken(p, on) {
		return "node(s) didn't have free ports for the requested pod ports"
	}
	return fits(p, n, on)
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// portsTaken is whether a host port p asks for is in use on the node.
func portsTaken(p *corev1.Pod, on []*corev1.Pod) bool {
	type port struct {
		ip    string
		proto corev1.Protocol
		port  int32
	}
	used := map[port]bool{}
	for _, o := range on {
		for _, c := range o.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.HostPort > 0 {
					used[port{cp.HostIP, cp.Protocol, cp.HostPort}] = true
				}
			}
		}
	}
	for _, c := range p.Spec.Containers {
		for _, cp := range c.Ports {
			if cp.HostPort == 0 {
				continue
			}
			for u := range used {
				if u.port == cp.HostPort && u.proto == cp.Protocol && (u.ip == cp.HostIP || u.ip == "" || u.ip == "0.0.0.0" || cp.HostIP == "" || cp.HostIP == "0.0.0.0") {
					return true
				}
			}
		}
	}
	return false
}
