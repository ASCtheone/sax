package controller

import (
	"context"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	coordinationlisters "k8s.io/client-go/listers/coordination/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
)

// DefaultNodeGracePeriod is how long a node may go without renewing its
// lease or status before it is NotReady (Unknown), as Kubernetes'.
const DefaultNodeGracePeriod = 40 * time.Second

// The taints a node gets while it isn't ready: its pods leave once their
// tolerations of them run out.
var (
	unreachableTaint = corev1.Taint{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute}
	notReadyTaint    = corev1.Taint{Key: corev1.TaintNodeNotReady, Effect: corev1.TaintEffectNoExecute}
)

// nodeLifecycle watches nodes' heartbeats, as kube-controller-manager's
// node lifecycle controller does: a node that stops is marked Unknown
// and tainted, and its pods are evicted as their tolerations allow; pods
// bound to nodes that no longer exist are removed.
type nodeLifecycle struct {
	client kubernetes.Interface
	nodes  corelisters.NodeLister
	leases coordinationlisters.LeaseLister
	pods   corelisters.PodLister
	now    func() time.Time
	grace  time.Duration
	logf   Logf
	events record.EventRecorder
	// seen are the nodes RegisteredNode was recorded for
	seen map[string]bool
}

func newNodeLifecycle(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) *nodeLifecycle {
	// the informers have to exist before the factory starts
	f.Core().V1().Nodes().Informer()
	f.Core().V1().Pods().Informer()
	f.Coordination().V1().Leases().Informer()
	return &nodeLifecycle{client: client, nodes: f.Core().V1().Nodes().Lister(), leases: f.Coordination().V1().Leases().Lister(),
		pods: f.Core().V1().Pods().Lister(), now: o.Now, grace: o.NodeGracePeriod, logf: o.Logf,
		events: discard, seen: map[string]bool{}}
}

// run checks the nodes every period until ctx ends.
func (c *nodeLifecycle) run(ctx context.Context, period time.Duration) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		c.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *nodeLifecycle) check(ctx context.Context) {
	nodes, err := c.nodes.List(labels.Everything())
	if err != nil {
		return
	}
	exists := map[string]bool{}
	for _, n := range nodes {
		exists[n.Name] = true
		c.registered(n)
		if err := c.monitor(ctx, n); err != nil && ctx.Err() == nil && !apierrors.IsConflict(err) {
			c.logf("node %s: %v", n.Name, err)
		}
	}
	pods, err := c.pods.List(labels.Everything())
	if err != nil {
		return
	}
	c.forget(exists)
	for _, p := range pods {
		if err := c.evict(ctx, p, exists); err != nil && ctx.Err() == nil && !apierrors.IsNotFound(err) {
			c.logf("pod %s/%s: %v", p.Namespace, p.Name, err)
		}
	}
}

// monitor marks a silent node Unknown, and keeps its taints in step with
// its readiness.
func (c *nodeLifecycle) monitor(ctx context.Context, n *corev1.Node) error {
	ready := readyCondition(n)
	if ready != nil && ready.Status != corev1.ConditionUnknown && c.now().Sub(c.lastHeartbeat(n, ready)) > c.grace {
		upd := n.DeepCopy()
		now := metav1.NewTime(c.now())
		for i := range upd.Status.Conditions {
			cond := &upd.Status.Conditions[i]
			if cond.Status != corev1.ConditionUnknown {
				cond.Status, cond.Reason, cond.Message = corev1.ConditionUnknown, "NodeStatusUnknown", "Kubelet stopped posting node status."
				cond.LastTransitionTime = now
			}
		}
		updated, err := c.client.CoreV1().Nodes().UpdateStatus(ctx, upd, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
		c.logf("node %s: not heard from for %s: NotReady", n.Name, c.grace)
		c.events.Eventf(updated, corev1.EventTypeNormal, reasonNodeNotReady, "Node %s status is now: NodeNotReady", n.Name)
		n, ready = updated, readyCondition(updated)
	}
	if ready != nil && ready.Status != corev1.ConditionTrue {
		if err := c.markPodsNotReady(ctx, n.Name); err != nil {
			return err
		}
	}
	want := map[string]bool{}
	switch {
	case ready == nil || ready.Status == corev1.ConditionTrue:
	case ready.Status == corev1.ConditionUnknown:
		want[unreachableTaint.Key] = true
	default:
		want[notReadyTaint.Key] = true
	}
	return c.taint(ctx, n, want)
}

// markPodsNotReady marks the pods of a node that isn't ready not ready,
// as no one checks them: services stop sending them traffic at once.
func (c *nodeLifecycle) markPodsNotReady(ctx context.Context, node string) error {
	pods, err := c.pods.List(labels.Everything())
	if err != nil {
		return err
	}
	now := metav1.NewTime(c.now())
	for _, p := range pods {
		if p.Spec.NodeName != node {
			continue
		}
		upd := p.DeepCopy()
		changed := false
		for i := range upd.Status.Conditions {
			cond := &upd.Status.Conditions[i]
			if cond.Type == corev1.PodReady && cond.Status != corev1.ConditionFalse {
				cond.Status, cond.Reason, cond.Message, cond.LastTransitionTime = corev1.ConditionFalse, "NodeNotReady", "The node is not ready.", now
				changed = true
			}
		}
		if !changed {
			continue
		}
		if _, err := c.client.CoreV1().Pods(p.Namespace).UpdateStatus(ctx, upd, metav1.UpdateOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		c.events.Event(p, corev1.EventTypeWarning, reasonNodeNotReady, "Node is not ready")
	}
	return nil
}

// registered records a RegisteredNode event the first time this leader
// sees n, as Kubernetes' node controller does.
func (c *nodeLifecycle) registered(n *corev1.Node) {
	if c.seen[n.Name] {
		return
	}
	c.seen[n.Name] = true
	c.events.Eventf(n, corev1.EventTypeNormal, reasonRegisteredNode, "Node %s event: Registered Node %s in Controller", n.Name, n.Name)
}

// forget drops the nodes that are gone from seen.
func (c *nodeLifecycle) forget(exists map[string]bool) {
	for name := range c.seen {
		if !exists[name] {
			delete(c.seen, name)
		}
	}
}

// lastHeartbeat is when the node was last heard from: its lease's
// renewal, or its Ready condition's heartbeat.
func (c *nodeLifecycle) lastHeartbeat(n *corev1.Node, ready *corev1.NodeCondition) time.Time {
	last := ready.LastHeartbeatTime.Time
	if l, err := c.leases.Leases(corev1.NamespaceNodeLease).Get(n.Name); err == nil && renewed(l).After(last) {
		last = renewed(l)
	}
	if last.IsZero() { // never heard from: since it registered
		last = n.CreationTimestamp.Time
	}
	return last
}

func renewed(l *coordinationv1.Lease) time.Time {
	if l.Spec.RenewTime == nil {
		return time.Time{}
	}
	return l.Spec.RenewTime.Time
}

func readyCondition(n *corev1.Node) *corev1.NodeCondition {
	for i := range n.Status.Conditions {
		if n.Status.Conditions[i].Type == corev1.NodeReady {
			return &n.Status.Conditions[i]
		}
	}
	return nil
}

// taint sets the node's not-ready and unreachable taints to want.
func (c *nodeLifecycle) taint(ctx context.Context, n *corev1.Node, want map[string]bool) error {
	var taints []corev1.Taint
	have := map[string]bool{}
	changed := false
	for _, t := range n.Spec.Taints {
		managed := t.Key == unreachableTaint.Key || t.Key == notReadyTaint.Key
		if managed && t.Effect == corev1.TaintEffectNoExecute && !want[t.Key] {
			changed = true
			continue
		}
		have[t.Key] = have[t.Key] || managed && t.Effect == corev1.TaintEffectNoExecute
		taints = append(taints, t)
	}
	now := metav1.NewTime(c.now())
	for _, t := range []corev1.Taint{unreachableTaint, notReadyTaint} {
		if want[t.Key] && !have[t.Key] {
			t.TimeAdded = &now
			taints = append(taints, t)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	upd := n.DeepCopy()
	upd.Spec.Taints = taints
	_, err := c.client.CoreV1().Nodes().Update(ctx, upd, metav1.UpdateOptions{})
	return err
}

// evict deletes a pod whose node is gone, or whose node's NoExecute
// taints it no longer tolerates.
func (c *nodeLifecycle) evict(ctx context.Context, p *corev1.Pod, exists map[string]bool) error {
	if p.Spec.NodeName == "" {
		return nil
	}
	if !exists[p.Spec.NodeName] { // nothing will finish it: at once
		zero := int64(0)
		c.logf("pod %s/%s: node %s is gone: deleting it", p.Namespace, p.Name, p.Spec.NodeName)
		return c.client.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero})
	}
	if p.DeletionTimestamp != nil {
		return nil
	}
	n, err := c.nodes.Get(p.Spec.NodeName)
	if err != nil {
		return nil
	}
	if !c.evictable(p, n) {
		return nil
	}
	c.logf("pod %s/%s: evicted from node %s (NoExecute taint)", p.Namespace, p.Name, n.Name)
	return c.client.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{})
}

// evictable is whether a NoExecute taint of the node's has outlasted the
// pod's toleration of it.
func (c *nodeLifecycle) evictable(p *corev1.Pod, n *corev1.Node) bool {
	for _, t := range n.Spec.Taints {
		if t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		tolerated, forever, until := false, false, time.Time{}
		for _, tol := range p.Spec.Tolerations {
			if !tol.ToleratesTaint(klog.Background(), &t, false) {
				continue
			}
			tolerated = true
			if tol.TolerationSeconds == nil {
				forever = true
				continue
			}
			added := n.CreationTimestamp.Time
			if t.TimeAdded != nil {
				added = t.TimeAdded.Time
			}
			if end := added.Add(time.Duration(*tol.TolerationSeconds) * time.Second); end.After(until) {
				until = end
			}
		}
		if !tolerated || !forever && c.now().After(until) {
			return true
		}
	}
	return false
}
