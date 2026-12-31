package controller

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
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

var stsKind = appsv1.SchemeGroupVersion.WithKind("StatefulSet")

// statefulSets run a StatefulSet's pods as kube-controller-manager's
// controller does: <name>-<ordinal>, each with a stable hostname under
// the set's service, created in order and removed in reverse, and
// updated from the highest ordinal down to the partition.
type statefulSets struct {
	client  kubernetes.Interface
	sets    appslisters.StatefulSetLister
	pods    corelisters.PodLister
	history history
	exp     *expectations
	now     func() time.Time
	logf    Logf
	events  record.EventRecorder
	*loop
}

func newStatefulSets(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*statefulSets, error) {
	c := &statefulSets{client: client, sets: f.Apps().V1().StatefulSets().Lister(), pods: f.Core().V1().Pods().Lister(),
		history: history{client, f.Apps().V1().ControllerRevisions().Lister()}, exp: newExpectations(now), now: now, logf: logf, events: discard}
	c.loop = newLoop("statefulset", logf, c.sync)
	if _, err := f.Apps().V1().StatefulSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.add,
		UpdateFunc: func(_, obj any) { c.add(obj) },
		DeleteFunc: func(obj any) { c.exp.forget(key(object(obj))) },
	}); err != nil {
		return nil, err
	}
	_, err := f.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { c.podChanged(obj, true, false) },
		UpdateFunc: c.podReplaced,
		DeleteFunc: func(obj any) { c.podChanged(obj, false, true) },
	})
	return c, err
}

// podReplaced is a pod's update, or a pod deleted and created again under
// its name: a relist after a dropped watch shows that as one update, and
// both must count against the set's expectations or it waits on them
// until they lapse.
func (c *statefulSets) podReplaced(old, obj any) {
	o, n := object(old), object(obj)
	if o != nil && n != nil && o.GetUID() != n.GetUID() {
		c.podChanged(old, false, true)
		c.podChanged(obj, true, false)
		return
	}
	c.podChanged(obj, false, false)
}

func (c *statefulSets) podChanged(obj any, added, deleted bool) {
	p := object(obj)
	if p == nil {
		return
	}
	ref := metav1.GetControllerOfNoCopy(p)
	if ref == nil || ref.Kind != stsKind.Kind || ref.APIVersion != stsKind.GroupVersion().String() {
		return
	}
	k := p.GetNamespace() + "/" + ref.Name
	if added || deleted {
		c.exp.observed(k, added)
	}
	c.q.Add(k)
}

// ordinal is the pod's ordinal in set name, -1 if its name isn't one.
func ordinal(set, pod string) int {
	rest, ok := strings.CutPrefix(pod, set+"-")
	if !ok {
		return -1
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 || strconv.Itoa(n) != rest {
		return -1
	}
	return n
}

// stsSync is one sync of a StatefulSet.
type stsSync struct {
	c             *statefulSets
	set           *appsv1.StatefulSet
	key           string
	current, next *appsv1.ControllerRevision // status.currentRevision's, and the template's
	currentTmpl   *corev1.PodTemplateSpec
	start, end    int                 // the ordinals it runs: [start, end)
	slots         map[int]*corev1.Pod // its pods, by ordinal
	condemned     []*corev1.Pod       // those past the ordinals, highest first
	ordered       bool                // OrderedReady: one pod at a time
	wait          time.Duration       // when a pod becomes available
}

func (c *statefulSets) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	set, err := c.sets.StatefulSets(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	sel, err := metav1.LabelSelectorAsSelector(set.Spec.Selector)
	if err != nil || sel.Empty() {
		return nil
	}
	all, err := c.pods.Pods(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	mine, claimErr := claim(ctx, set, stsKind, sel, all, func(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (metav1.Object, error) {
		return c.client.CoreV1().Pods(ns).Patch(ctx, name, pt, data, o, sub...)
	}, func(ctx context.Context) (metav1.Object, error) {
		return c.client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
	})
	if set.DeletionTimestamp != nil {
		return claimErr
	}
	s, err := c.prepare(ctx, k, set, mine)
	if err != nil {
		return err
	}
	var stepErr error
	if c.exp.satisfied(k) {
		stepErr = s.step(ctx)
	}
	if err := s.updateStatus(ctx); err != nil {
		return err
	}
	if s.wait > 0 {
		c.q.AddAfter(k, s.wait)
	}
	if stepErr != nil {
		return stepErr
	}
	return claimErr
}

func (c *statefulSets) prepare(ctx context.Context, k string, set *appsv1.StatefulSet, mine []*corev1.Pod) (*stsSync, error) {
	live := map[string]bool{set.Status.CurrentRevision: true}
	for _, p := range mine {
		live[p.Labels[revisionLabel]] = true
	}
	next, revs, err := c.history.sync(ctx, historyOwner{obj: set, kind: stsKind, template: &set.Spec.Template, collisions: set.Status.CollisionCount,
		limit: set.Spec.RevisionHistoryLimit, collided: func(ctx context.Context, n int32) error {
			upd := set.DeepCopy()
			upd.Status.CollisionCount = &n
			_, err := c.client.AppsV1().StatefulSets(set.Namespace).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
			return err
		}}, live)
	if err != nil {
		return nil, err
	}
	s := &stsSync{c: c, set: set, key: k, current: next, next: next, currentTmpl: &set.Spec.Template, slots: map[int]*corev1.Pod{},
		ordered: set.Spec.PodManagementPolicy != appsv1.ParallelPodManagement}
	if i := slices.IndexFunc(revs, func(cr *appsv1.ControllerRevision) bool { return cr.Name == set.Status.CurrentRevision }); i >= 0 && revs[i] != next {
		if tmpl, err := revisionTemplate(revs[i]); err == nil {
			s.current, s.currentTmpl = revs[i], tmpl
		}
	}
	if set.Spec.Ordinals != nil {
		s.start = int(set.Spec.Ordinals.Start)
	}
	s.end = s.start + int(*set.Spec.Replicas)
	for _, p := range mine {
		switch n := ordinal(set.Name, p.Name); {
		case n < 0:
		case n >= s.start && n < s.end:
			s.slots[n] = p
		default:
			s.condemned = append(s.condemned, p)
		}
	}
	slices.SortFunc(s.condemned, func(a, b *corev1.Pod) int { return ordinal(set.Name, b.Name) - ordinal(set.Name, a.Name) })
	return s, nil
}

// healthy is whether the pod is running, ready and available.
func (s *stsSync) healthy(p *corev1.Pod) bool {
	if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning {
		return false
	}
	ok, wait := available(p, s.set.Spec.MinReadySeconds, s.c.now())
	if wait > 0 && (s.wait == 0 || wait < s.wait) {
		s.wait = wait
	}
	return ok
}

func finished(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded
}

// step moves the set toward its spec: missing and finished pods replaced
// in ordinal order, condemned pods removed highest first, then the
// rolling update. OrderedReady stops at the first pod not yet healthy.
func (s *stsSync) step(ctx context.Context) error {
	for n := s.start; n < s.end; n++ {
		p := s.slots[n]
		switch {
		case p == nil:
			if err := s.create(ctx, n); err != nil || s.ordered {
				return err
			}
		case finished(p) && p.DeletionTimestamp == nil:
			if err := s.delete(ctx, p); err != nil || s.ordered {
				return err
			}
		case s.ordered && !s.healthy(p):
			return nil // wait for it
		}
	}
	for _, p := range s.condemned {
		if p.DeletionTimestamp != nil {
			if s.ordered {
				return nil
			}
			continue
		}
		if s.ordered && s.unhealthyBesides(p) {
			return nil
		}
		if err := s.condemnClaims(ctx, p); err != nil {
			return err
		}
		if err := s.delete(ctx, p); err != nil || s.ordered {
			return err
		}
	}
	if s.set.Spec.UpdateStrategy.Type != appsv1.RollingUpdateStatefulSetStrategyType {
		return nil
	}
	for n := s.end - 1; n >= s.start+s.partition(); n-- {
		p := s.slots[n]
		if p == nil || p.DeletionTimestamp != nil {
			return nil // wait for it to go and come back
		}
		if p.Labels[revisionLabel] != s.next.Name {
			return s.delete(ctx, p)
		}
		if !s.healthy(p) {
			return nil
		}
	}
	return nil
}

func (s *stsSync) partition() int {
	if ru := s.set.Spec.UpdateStrategy.RollingUpdate; ru != nil && ru.Partition != nil {
		return int(*ru.Partition)
	}
	return 0
}

// unhealthyBesides is whether any of the set's pods but p isn't healthy.
func (s *stsSync) unhealthyBesides(p *corev1.Pod) bool {
	for _, o := range s.slots {
		if o != p && !s.healthy(o) {
			return true
		}
	}
	for _, o := range s.condemned {
		if o != p && o.DeletionTimestamp == nil && !s.healthy(o) {
			return true
		}
	}
	return false
}

// revisionFor is the revision ordinal n's new pod gets: the current one
// below the partition, or, without one, below the pods a rollout hasn't
// reached. An explicit partition of 0 is not "none" (as in Kubernetes):
// else a pod the rollout just deleted comes back at the old revision
// while the status lags, and the rollout deletes it again.
func (s *stsSync) revisionFor(n int) (*appsv1.ControllerRevision, *corev1.PodTemplateSpec) {
	ru := s.set.Spec.UpdateStrategy.RollingUpdate
	noPartition := ru == nil || ru.Partition == nil
	if s.set.Spec.UpdateStrategy.Type == appsv1.RollingUpdateStatefulSetStrategyType && s.current != s.next &&
		(n < s.start+s.partition() || noPartition && n < s.start+int(s.set.Status.CurrentReplicas)) {
		return s.current, s.currentTmpl
	}
	return s.next, &s.set.Spec.Template
}

func (s *stsSync) create(ctx context.Context, n int) error {
	rev, tmpl := s.revisionFor(n)
	p := statefulPod(s.set, tmpl, rev.Name, n)
	if err := s.ensureClaims(ctx, n); err != nil {
		return err
	}
	s.c.exp.expect(s.key, 1, 0)
	_, err := s.c.client.CoreV1().Pods(s.set.Namespace).Create(ctx, p, metav1.CreateOptions{})
	if err != nil {
		s.c.exp.observed(s.key, true)
		if apierrors.IsAlreadyExists(err) {
			return nil // the old one is still going
		}
		s.c.events.Eventf(s.set, corev1.EventTypeWarning, reasonFailedCreate, "create Pod %s in StatefulSet %s failed error: %v", p.Name, s.set.Name, err)
		return fmt.Errorf("create pod %s: %w", p.Name, err)
	}
	s.c.events.Eventf(s.set, corev1.EventTypeNormal, reasonSuccessfulCreate, "create Pod %s in StatefulSet %s successful", p.Name, s.set.Name)
	return nil
}

func (s *stsSync) delete(ctx context.Context, p *corev1.Pod) error {
	s.c.exp.expect(s.key, 0, 1)
	uid := p.UID
	err := s.c.client.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil {
		s.c.exp.observed(s.key, false)
		if !apierrors.IsNotFound(err) {
			s.c.events.Eventf(s.set, corev1.EventTypeWarning, reasonFailedDelete, "delete Pod %s in StatefulSet %s failed error: %v", p.Name, s.set.Name, err)
			return fmt.Errorf("delete pod %s: %w", p.Name, err)
		}
		return nil
	}
	s.c.events.Eventf(s.set, corev1.EventTypeNormal, reasonSuccessfulDelete, "delete Pod %s in StatefulSet %s successful", p.Name, s.set.Name)
	return nil
}

// statefulPod is the set's pod for ordinal n, from tmpl (of revision).
func statefulPod(set *appsv1.StatefulSet, tmpl *corev1.PodTemplateSpec, revision string, n int) *corev1.Pod {
	t := tmpl.DeepCopy()
	name := fmt.Sprintf("%s-%d", set.Name, n)
	l := map[string]string{}
	for k, v := range t.Labels {
		l[k] = v
	}
	l[revisionLabel] = revision
	l[appsv1.StatefulSetPodNameLabel] = name
	l[appsv1.PodIndexLabel] = strconv.Itoa(n)
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: set.Namespace, Labels: l, Annotations: t.Annotations,
			OwnerReferences: []metav1.OwnerReference{ownerRef(set, stsKind)}},
		Spec: t.Spec,
	}
	p.Spec.Hostname, p.Spec.Subdomain = name, set.Spec.ServiceName
	withClaims(p, set, n)
	return p
}

func (s *stsSync) updateStatus(ctx context.Context) error {
	set := s.set
	st := set.Status.DeepCopy()
	st.ObservedGeneration = set.Generation
	st.UpdateRevision = s.next.Name
	if st.CurrentRevision == "" {
		st.CurrentRevision = s.next.Name
	}
	var replicas, ready, avail, current, updated int32
	for _, p := range s.all() {
		if p.DeletionTimestamp != nil {
			continue
		}
		replicas++
		if _, ok := readySince(p); ok && p.Status.Phase == corev1.PodRunning {
			ready++
		}
		if s.healthy(p) {
			avail++
		}
		switch p.Labels[revisionLabel] {
		case st.CurrentRevision:
			current++
		}
		if p.Labels[revisionLabel] == s.next.Name {
			updated++
		}
	}
	st.Replicas, st.ReadyReplicas, st.AvailableReplicas, st.CurrentReplicas, st.UpdatedReplicas = replicas, ready, avail, current, updated
	// a finished rollout: the update revision is current
	if updated == *set.Spec.Replicas && replicas == updated && ready == replicas {
		st.CurrentRevision, st.CurrentReplicas = s.next.Name, updated
	}
	if apiequality.Semantic.DeepEqual(st, &set.Status) {
		return nil
	}
	upd := set.DeepCopy()
	upd.Status = *st
	_, err := s.c.client.AppsV1().StatefulSets(set.Namespace).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
	return err
}

func (s *stsSync) all() []*corev1.Pod {
	out := slices.Clone(s.condemned)
	for _, p := range s.slots {
		out = append(out, p)
	}
	return out
}
