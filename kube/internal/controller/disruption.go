package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	policylisters "k8s.io/client-go/listers/policy/v1"
	"k8s.io/client-go/tools/cache"
)

// disruptedTimeout is how long an eviction counts against a budget
// before its pod starts going: Kubernetes' DeletionTimeout.
const disruptedTimeout = 2 * time.Minute

// disruption keeps each PodDisruptionBudget's status: its healthy pods,
// how many it needs, and so how many evictions it allows now, as
// kube-controller-manager's disruption controller does.
type disruption struct {
	client   kubernetes.Interface
	budgets  policylisters.PodDisruptionBudgetLister
	pods     corelisters.PodLister
	rs       appslisters.ReplicaSetLister
	deploys  appslisters.DeploymentLister
	stateful appslisters.StatefulSetLister
	now      func() time.Time
	logf     Logf
	*loop
}

func newDisruption(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*disruption, error) {
	c := &disruption{client: client, budgets: f.Policy().V1().PodDisruptionBudgets().Lister(), pods: f.Core().V1().Pods().Lister(),
		rs: f.Apps().V1().ReplicaSets().Lister(), deploys: f.Apps().V1().Deployments().Lister(), stateful: f.Apps().V1().StatefulSets().Lister(),
		now: now, logf: logf}
	c.loop = newLoop("disruption", logf, c.sync)
	if _, err := f.Policy().V1().PodDisruptionBudgets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.add, UpdateFunc: func(_, obj any) { c.add(obj) },
	}); err != nil {
		return nil, err
	}
	inNamespace := func(obj any) {
		if m := object(obj); m != nil {
			c.namespace(m.GetNamespace())
		}
	}
	// a controller's scale changes what a budget expects
	for _, inf := range []cache.SharedIndexInformer{f.Core().V1().Pods().Informer(), f.Apps().V1().ReplicaSets().Informer(),
		f.Apps().V1().Deployments().Informer(), f.Apps().V1().StatefulSets().Informer()} {
		if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: inNamespace, UpdateFunc: func(_, obj any) { inNamespace(obj) }, DeleteFunc: inNamespace,
		}); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// namespace queues the namespace's budgets.
func (c *disruption) namespace(ns string) {
	budgets, _ := c.budgets.PodDisruptionBudgets(ns).List(labels.Everything())
	for _, b := range budgets {
		c.add(b)
	}
}

func (c *disruption) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	pdb, err := c.budgets.PodDisruptionBudgets(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	st := pdb.Status.DeepCopy()
	st.ObservedGeneration = pdb.Generation
	pods, err := c.selected(pdb)
	if err != nil {
		return err
	}
	now := c.now()
	expected, desired, failure := c.need(pdb, pods)
	st.DisruptedPods = c.disrupted(pdb, pods, now)
	healthy := int32(0)
	for _, p := range pods {
		if _, evicted := st.DisruptedPods[p.Name]; !evicted && p.DeletionTimestamp == nil && healthyPod(p) {
			healthy++
		}
	}
	st.CurrentHealthy, st.DesiredHealthy, st.ExpectedPods = healthy, desired, expected
	st.DisruptionsAllowed = max(0, healthy-desired)
	cond := metav1.Condition{Type: policyv1.DisruptionAllowedCondition, Status: metav1.ConditionTrue, Reason: policyv1.SufficientPodsReason}
	switch {
	case failure != "":
		st.DisruptionsAllowed = 0
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, policyv1.SyncFailedReason, failure
	case st.DisruptionsAllowed == 0:
		cond.Status, cond.Reason = metav1.ConditionFalse, policyv1.InsufficientPodsReason
	}
	cond.ObservedGeneration = pdb.Generation
	meta.SetStatusCondition(&st.Conditions, cond)
	if apiequality.Semantic.DeepEqual(st, &pdb.Status) {
		return nil
	}
	upd := pdb.DeepCopy()
	upd.Status = *st
	_, err = c.client.PolicyV1().PodDisruptionBudgets(ns).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
	return err
}

// selected are the pods the budget selects: none without a selector, all
// in its namespace with an empty one (policy/v1).
func (c *disruption) selected(pdb *policyv1.PodDisruptionBudget) ([]*corev1.Pod, error) {
	if pdb.Spec.Selector == nil {
		return nil, nil
	}
	sel, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
	if err != nil {
		return nil, nil
	}
	return c.pods.Pods(pdb.Namespace).List(sel)
}

// disrupted are the budget's recorded evictions still pending: those
// whose pods haven't started going, for up to disruptedTimeout.
func (c *disruption) disrupted(pdb *policyv1.PodDisruptionBudget, pods []*corev1.Pod, now time.Time) map[string]metav1.Time {
	byName := map[string]*corev1.Pod{}
	for _, p := range pods {
		byName[p.Name] = p
	}
	var out map[string]metav1.Time
	next := time.Duration(0)
	for name, at := range pdb.Status.DisruptedPods {
		p := byName[name]
		expires := at.Add(disruptedTimeout).Sub(now)
		if p == nil || p.DeletionTimestamp != nil || expires <= 0 {
			continue
		}
		if out == nil {
			out = map[string]metav1.Time{}
		}
		out[name] = at
		if next == 0 || expires < next {
			next = expires
		}
	}
	if next > 0 {
		c.q.AddAfter(key(pdb), next)
	}
	return out
}

// need is how many pods the budget expects and how many must be healthy;
// failure says why it can't tell.
func (c *disruption) need(pdb *policyv1.PodDisruptionBudget, pods []*corev1.Pod) (expected, desired int32, failure string) {
	s := pdb.Spec
	if s.MinAvailable != nil && s.MinAvailable.Type == intstr.Int {
		return int32(len(pods)), s.MinAvailable.IntVal, ""
	}
	expected, failure = c.expected(pods)
	if failure != "" {
		return 0, 0, failure
	}
	switch {
	case s.MaxUnavailable != nil:
		n, err := intstr.GetScaledValueFromIntOrPercent(s.MaxUnavailable, int(expected), true)
		if err != nil {
			return 0, 0, err.Error()
		}
		return expected, max(0, expected-int32(n)), ""
	case s.MinAvailable != nil:
		n, err := intstr.GetScaledValueFromIntOrPercent(s.MinAvailable, int(expected), true)
		if err != nil {
			return 0, 0, err.Error()
		}
		return expected, int32(n), ""
	}
	return expected, expected, "" // neither: no disruptions
}

// expected is the scale of the pods' controllers, summed once each.
func (c *disruption) expected(pods []*corev1.Pod) (int32, string) {
	seen := map[types.UID]bool{}
	total := int32(0)
	for _, p := range pods {
		uid, n, err := c.scale(p)
		if err != nil {
			return 0, err.Error()
		}
		if !seen[uid] {
			seen[uid] = true
			total += n
		}
	}
	return total, ""
}

// scale is the replicas of the scalable controller that owns the pod: a
// Deployment (through its ReplicaSet), a ReplicaSet or a StatefulSet.
func (c *disruption) scale(p *corev1.Pod) (types.UID, int32, error) {
	ref := metav1.GetControllerOfNoCopy(p)
	if ref == nil {
		return "", 0, fmt.Errorf("found no controller ref for pod %q", p.Name)
	}
	switch ref.Kind {
	case "ReplicaSet":
		rs, err := c.rs.ReplicaSets(p.Namespace).Get(ref.Name)
		if err != nil || rs.UID != ref.UID {
			return "", 0, fmt.Errorf("found no ReplicaSet %q for pod %q", ref.Name, p.Name)
		}
		if dref := metav1.GetControllerOfNoCopy(rs); dref != nil && dref.Kind == "Deployment" {
			if d, err := c.deploys.Deployments(p.Namespace).Get(dref.Name); err == nil && d.UID == dref.UID {
				return d.UID, replicas(d.Spec.Replicas), nil
			}
		}
		return rs.UID, replicas(rs.Spec.Replicas), nil
	case "StatefulSet":
		s, err := c.stateful.StatefulSets(p.Namespace).Get(ref.Name)
		if err != nil || s.UID != ref.UID {
			return "", 0, fmt.Errorf("found no StatefulSet %q for pod %q", ref.Name, p.Name)
		}
		return s.UID, replicas(s.Spec.Replicas), nil
	}
	return "", 0, fmt.Errorf("pod %q is controlled by a %s, which has no scale", p.Name, ref.Kind)
}

func replicas(n *int32) int32 {
	if n == nil {
		return 1
	}
	return *n
}

// healthyPod is whether the pod is running and ready.
func healthyPod(p *corev1.Pod) bool {
	_, ready := readySince(p)
	return ready && p.Status.Phase == corev1.PodRunning
}
