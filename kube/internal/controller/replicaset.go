package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
)

var rsKind = appsv1.SchemeGroupVersion.WithKind("ReplicaSet")

// burst is the most pods a ReplicaSet creates or deletes in one sync.
const burst = 500

// replicaSets keeps each ReplicaSet's pods at its replicas.
type replicaSets struct {
	client kubernetes.Interface
	rs     appslisters.ReplicaSetLister
	pods   corelisters.PodLister
	exp    *expectations
	now    func() time.Time
	events record.EventRecorder
	*loop
}

func newReplicaSets(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*replicaSets, error) {
	c := &replicaSets{client: client, rs: f.Apps().V1().ReplicaSets().Lister(), pods: f.Core().V1().Pods().Lister(),
		exp: newExpectations(now), now: now, events: discard}
	c.loop = newLoop("replicaset", logf, c.sync)
	if _, err := f.Apps().V1().ReplicaSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.add,
		UpdateFunc: func(_, obj any) { c.add(obj) },
		DeleteFunc: func(obj any) {
			c.exp.forget(key(object(obj)))
			c.add(obj)
		},
	}); err != nil {
		return nil, err
	}
	_, err := f.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) { c.podChanged(obj, true, false) },
		UpdateFunc: func(old, obj any) {
			c.podChanged(old, false, false)
			c.podChanged(obj, false, false)
		},
		DeleteFunc: func(obj any) { c.podChanged(obj, false, true) },
	})
	return c, err
}

func key(m metav1.Object) string {
	if m == nil {
		return ""
	}
	return m.GetNamespace() + "/" + m.GetName()
}

// podChanged queues the pod's ReplicaSet, or for an orphan, those that
// select it; and counts what was expected.
func (c *replicaSets) podChanged(obj any, added, deleted bool) {
	p := object(obj)
	if p == nil {
		return
	}
	if ref := metav1.GetControllerOfNoCopy(p); ref != nil {
		if ref.Kind != rsKind.Kind || ref.APIVersion != rsKind.GroupVersion().String() {
			return
		}
		k := p.GetNamespace() + "/" + ref.Name
		if added || deleted {
			c.exp.observed(k, added)
		}
		c.q.Add(k)
		return
	}
	all, err := c.rs.ReplicaSets(p.GetNamespace()).List(labels.Everything())
	if err != nil {
		return
	}
	for _, rs := range all {
		if sel, err := metav1.LabelSelectorAsSelector(rs.Spec.Selector); err == nil && !sel.Empty() && sel.Matches(labels.Set(p.GetLabels())) {
			c.add(rs)
		}
	}
}

func (c *replicaSets) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	rs, err := c.rs.ReplicaSets(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	sel, err := metav1.LabelSelectorAsSelector(rs.Spec.Selector)
	if err != nil || sel.Empty() {
		return nil // the server doesn't store these
	}
	all, err := c.pods.Pods(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	mine, claimErr := claim(ctx, rs, rsKind, sel, all, func(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (metav1.Object, error) {
		return c.client.CoreV1().Pods(ns).Patch(ctx, name, pt, data, o, sub...)
	}, func(ctx context.Context) (metav1.Object, error) {
		return c.client.AppsV1().ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{})
	})
	pods := slices.DeleteFunc(mine, func(p *corev1.Pod) bool { return !active(p) })
	var scaleErr error
	if c.exp.satisfied(k) && rs.DeletionTimestamp == nil {
		scaleErr = c.scale(ctx, k, rs, pods)
	}
	if err := c.updateStatus(ctx, rs, pods); err != nil {
		return err
	}
	if scaleErr != nil {
		return scaleErr
	}
	return claimErr
}

// scale creates or deletes pods to make replicas.
func (c *replicaSets) scale(ctx context.Context, k string, rs *appsv1.ReplicaSet, pods []*corev1.Pod) error {
	diff := len(pods) - int(*rs.Spec.Replicas)
	switch {
	case diff < 0:
		n := min(-diff, burst)
		c.exp.expect(k, n, 0)
		for i := range n {
			p, err := c.client.CoreV1().Pods(rs.Namespace).Create(ctx, podFor(rs), metav1.CreateOptions{})
			if err != nil {
				c.events.Eventf(rs, corev1.EventTypeWarning, reasonFailedCreate, "Error creating: %v", err)
				for range n - i {
					c.exp.observed(k, true)
				}
				return fmt.Errorf("create a pod: %w", err)
			}
			c.events.Eventf(rs, corev1.EventTypeNormal, reasonSuccessfulCreate, "Created pod: %s", p.Name)
		}
	case diff > 0:
		n := min(diff, burst)
		slices.SortStableFunc(pods, podRank)
		c.exp.expect(k, 0, n)
		var errs []error
		for _, p := range pods[:n] {
			uid := p.UID
			err := c.client.CoreV1().Pods(rs.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
			if err != nil {
				c.exp.observed(k, false)
				if !apierrors.IsNotFound(err) {
					c.events.Eventf(rs, corev1.EventTypeWarning, reasonFailedDelete, "Error deleting: %v", err)
					errs = append(errs, err)
				}
				continue
			}
			c.events.Eventf(rs, corev1.EventTypeNormal, reasonSuccessfulDelete, "Deleted pod: %s", p.Name)
		}
		if len(errs) > 0 {
			return fmt.Errorf("delete pods: %v", errs)
		}
	}
	return nil
}

// podFor is a new pod from rs's template.
func podFor(rs *appsv1.ReplicaSet) *corev1.Pod {
	t := rs.Spec.Template.DeepCopy()
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: rs.Name + "-", Namespace: rs.Namespace, Labels: t.Labels,
			Annotations: t.Annotations, OwnerReferences: []metav1.OwnerReference{ownerRef(rs, rsKind)}},
		Spec: t.Spec,
	}
}

// updateStatus writes rs's counts of its pods, if they changed, and queues
// it again for a pod that will become available.
func (c *replicaSets) updateStatus(ctx context.Context, rs *appsv1.ReplicaSet, pods []*corev1.Pod) error {
	now := c.now()
	st := appsv1.ReplicaSetStatus{Replicas: int32(len(pods)), ObservedGeneration: rs.Generation, Conditions: rs.Status.Conditions}
	tmpl := labels.SelectorFromSet(rs.Spec.Template.Labels)
	var soonest time.Duration
	for _, p := range pods {
		if tmpl.Matches(labels.Set(p.Labels)) {
			st.FullyLabeledReplicas++
		}
		if _, ready := readySince(p); ready {
			st.ReadyReplicas++
		}
		ok, wait := available(p, rs.Spec.MinReadySeconds, now)
		if ok {
			st.AvailableReplicas++
		} else if wait > 0 && (soonest == 0 || wait < soonest) {
			soonest = wait
		}
	}
	if soonest > 0 {
		c.q.AddAfter(key(rs), soonest+time.Second)
	}
	if apiequality.Semantic.DeepEqual(st, rs.Status) {
		return nil
	}
	rs = rs.DeepCopy()
	rs.Status = st
	_, err := c.client.AppsV1().ReplicaSets(rs.Namespace).UpdateStatus(ctx, rs, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
