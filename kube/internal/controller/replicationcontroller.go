package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

var rcKind = corev1.SchemeGroupVersion.WithKind("ReplicationController")

func init() {
	register(starter{name: "replicationcontroller", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newReplicationControllers(client, f, o.Now, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// replicationControllers keeps each ReplicationController's pods at its
// replicas, as the ReplicaSet controller does with a set-based selector
// (Kubernetes runs the same controller for both).
type replicationControllers struct {
	client kubernetes.Interface
	rcs    corelisters.ReplicationControllerLister
	pods   corelisters.PodLister
	exp    *expectations
	now    func() time.Time
	*loop
}

func newReplicationControllers(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*replicationControllers, error) {
	c := &replicationControllers{client: client, rcs: f.Core().V1().ReplicationControllers().Lister(), pods: f.Core().V1().Pods().Lister(),
		exp: newExpectations(now), now: now}
	c.loop = newLoop("replicationcontroller", logf, c.sync)
	if _, err := f.Core().V1().ReplicationControllers().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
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

// podChanged queues the pod's controller, or for an orphan, those that
// select it; and counts what was expected.
func (c *replicationControllers) podChanged(obj any, added, deleted bool) {
	p := object(obj)
	if p == nil {
		return
	}
	if ref := metav1.GetControllerOfNoCopy(p); ref != nil {
		if ref.Kind != rcKind.Kind || ref.APIVersion != rcKind.GroupVersion().String() {
			return
		}
		k := p.GetNamespace() + "/" + ref.Name
		if added || deleted {
			c.exp.observed(k, added)
		}
		c.q.Add(k)
		return
	}
	all, err := c.rcs.ReplicationControllers(p.GetNamespace()).List(labels.Everything())
	if err != nil {
		return
	}
	for _, rc := range all {
		if sel := labels.SelectorFromSet(rc.Spec.Selector); len(rc.Spec.Selector) > 0 && sel.Matches(labels.Set(p.GetLabels())) {
			c.add(rc)
		}
	}
}

func (c *replicationControllers) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	rc, err := c.rcs.ReplicationControllers(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if len(rc.Spec.Selector) == 0 || rc.Spec.Template == nil {
		return nil // the server doesn't store these
	}
	all, err := c.pods.Pods(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	mine, claimErr := claim(ctx, rc, rcKind, labels.SelectorFromSet(rc.Spec.Selector), all, func(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (metav1.Object, error) {
		return c.client.CoreV1().Pods(ns).Patch(ctx, name, pt, data, o, sub...)
	}, func(ctx context.Context) (metav1.Object, error) {
		return c.client.CoreV1().ReplicationControllers(ns).Get(ctx, name, metav1.GetOptions{})
	})
	pods := slices.DeleteFunc(mine, func(p *corev1.Pod) bool { return !active(p) })
	var scaleErr error
	if c.exp.satisfied(k) && rc.DeletionTimestamp == nil {
		scaleErr = c.scale(ctx, k, rc, pods)
	}
	if err := c.updateStatus(ctx, rc, pods); err != nil {
		return err
	}
	if scaleErr != nil {
		return scaleErr
	}
	return claimErr
}

// scale creates or deletes pods to make replicas.
func (c *replicationControllers) scale(ctx context.Context, k string, rc *corev1.ReplicationController, pods []*corev1.Pod) error {
	want := int32(1)
	if rc.Spec.Replicas != nil {
		want = *rc.Spec.Replicas
	}
	switch diff := len(pods) - int(want); {
	case diff < 0:
		n := min(-diff, burst)
		c.exp.expect(k, n, 0)
		for i := range n {
			if _, err := c.client.CoreV1().Pods(rc.Namespace).Create(ctx, podForRC(rc), metav1.CreateOptions{}); err != nil {
				for range n - i {
					c.exp.observed(k, true)
				}
				return fmt.Errorf("create a pod: %w", err)
			}
		}
	case diff > 0:
		n := min(diff, burst)
		slices.SortStableFunc(pods, podRank)
		c.exp.expect(k, 0, n)
		var errs []error
		for _, p := range pods[:n] {
			uid := p.UID
			err := c.client.CoreV1().Pods(rc.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
			if err != nil {
				c.exp.observed(k, false)
				if !apierrors.IsNotFound(err) {
					errs = append(errs, err)
				}
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("delete pods: %v", errs)
		}
	}
	return nil
}

// podForRC is a new pod from rc's template.
func podForRC(rc *corev1.ReplicationController) *corev1.Pod {
	t := rc.Spec.Template.DeepCopy()
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: rc.Name + "-", Namespace: rc.Namespace, Labels: t.Labels,
			Annotations: t.Annotations, OwnerReferences: []metav1.OwnerReference{ownerRef(rc, rcKind)}},
		Spec: t.Spec,
	}
}

// updateStatus writes rc's counts of its pods, if they changed, and
// queues it again for a pod that will become available.
func (c *replicationControllers) updateStatus(ctx context.Context, rc *corev1.ReplicationController, pods []*corev1.Pod) error {
	now := c.now()
	st := corev1.ReplicationControllerStatus{Replicas: int32(len(pods)), ObservedGeneration: rc.Generation, Conditions: rc.Status.Conditions}
	tmpl := labels.SelectorFromSet(rc.Spec.Template.Labels)
	var soonest time.Duration
	for _, p := range pods {
		if tmpl.Matches(labels.Set(p.Labels)) {
			st.FullyLabeledReplicas++
		}
		if _, ready := readySince(p); ready {
			st.ReadyReplicas++
		}
		ok, wait := available(p, rc.Spec.MinReadySeconds, now)
		if ok {
			st.AvailableReplicas++
		} else if wait > 0 && (soonest == 0 || wait < soonest) {
			soonest = wait
		}
	}
	if soonest > 0 {
		c.q.AddAfter(key(rc), soonest+time.Second)
	}
	if apiequality.Semantic.DeepEqual(st, rc.Status) {
		return nil
	}
	rc = rc.DeepCopy()
	rc.Status = st
	_, err := c.client.CoreV1().ReplicationControllers(rc.Namespace).UpdateStatus(ctx, rc, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
