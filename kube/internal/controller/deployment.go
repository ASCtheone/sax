package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
)

var deployKind = appsv1.SchemeGroupVersion.WithKind("Deployment")

// deployments roll each Deployment's template out through ReplicaSets:
// one for the current template, scaled up as the old ones scale down.
type deployments struct {
	client kubernetes.Interface
	d      appslisters.DeploymentLister
	rs     appslisters.ReplicaSetLister
	now    func() time.Time
	events record.EventRecorder
	*loop
}

func newDeployments(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*deployments, error) {
	c := &deployments{client: client, d: f.Apps().V1().Deployments().Lister(), rs: f.Apps().V1().ReplicaSets().Lister(), now: now, events: discard}
	c.loop = newLoop("deployment", logf, c.sync)
	if _, err := f.Apps().V1().Deployments().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.add, UpdateFunc: func(_, obj any) { c.add(obj) }, DeleteFunc: c.add,
	}); err != nil {
		return nil, err
	}
	_, err := f.Apps().V1().ReplicaSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.rsChanged,
		UpdateFunc: func(old, obj any) { c.rsChanged(old); c.rsChanged(obj) },
		DeleteFunc: c.rsChanged,
	})
	return c, err
}

// rsChanged queues the ReplicaSet's deployment, or for an orphan, those
// that select it (to adopt it).
func (c *deployments) rsChanged(obj any) {
	rs := object(obj)
	if rs == nil {
		return
	}
	if ref := metav1.GetControllerOfNoCopy(rs); ref != nil {
		if ref.Kind == deployKind.Kind && ref.APIVersion == deployKind.GroupVersion().String() {
			c.q.Add(rs.GetNamespace() + "/" + ref.Name)
		}
		return
	}
	all, err := c.d.Deployments(rs.GetNamespace()).List(labels.Everything())
	if err != nil {
		return
	}
	for _, d := range all {
		if sel, err := metav1.LabelSelectorAsSelector(d.Spec.Selector); err == nil && !sel.Empty() && sel.Matches(labels.Set(rs.GetLabels())) {
			c.add(d)
		}
	}
}

func (c *deployments) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	d, err := c.d.Deployments(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	d = d.DeepCopy()
	sel, err := metav1.LabelSelectorAsSelector(d.Spec.Selector)
	if err != nil || sel.Empty() || d.DeletionTimestamp != nil {
		return nil
	}
	all, err := c.rs.ReplicaSets(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	rss, err := claim(ctx, d, deployKind, sel, all, func(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (metav1.Object, error) {
		return c.client.AppsV1().ReplicaSets(ns).Patch(ctx, name, pt, data, o, sub...)
	}, func(ctx context.Context) (metav1.Object, error) {
		return c.client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	})
	if err != nil {
		return err
	}
	rss = copies(rss)
	newRS, old := split(d, rss)
	r := &rollout{c: c, d: d, newRS: newRS, old: old}
	if d.Spec.Paused {
		err = r.scalePaused(ctx)
	} else {
		err = r.step(ctx)
	}
	if err != nil {
		return err
	}
	if !d.Spec.Paused {
		if err := r.cleanup(ctx); err != nil {
			return err
		}
	}
	return r.updateStatus(ctx)
}

func copies(rss []*appsv1.ReplicaSet) []*appsv1.ReplicaSet {
	out := make([]*appsv1.ReplicaSet, len(rss))
	for i, rs := range rss {
		out[i] = rs.DeepCopy()
	}
	return out
}

// split is the deployment's new ReplicaSet (its template's; nil if none
// yet) and the old ones, oldest first.
func split(d *appsv1.Deployment, rss []*appsv1.ReplicaSet) (*appsv1.ReplicaSet, []*appsv1.ReplicaSet) {
	slices.SortStableFunc(rss, func(a, b *appsv1.ReplicaSet) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	var newRS *appsv1.ReplicaSet
	var old []*appsv1.ReplicaSet
	for _, rs := range rss {
		if newRS == nil && sameTemplate(&rs.Spec.Template, &d.Spec.Template) {
			newRS = rs
			continue
		}
		old = append(old, rs)
	}
	return newRS, old
}

// rollout is one sync of a deployment.
type rollout struct {
	c        *deployments
	d        *appsv1.Deployment
	newRS    *appsv1.ReplicaSet
	old      []*appsv1.ReplicaSet
	progress string // why progress was made in this sync, if it was
}

func (r *rollout) all() []*appsv1.ReplicaSet {
	if r.newRS == nil {
		return r.old
	}
	return append(slices.Clone(r.old), r.newRS)
}

// step moves the rollout on: the new ReplicaSet up, the old ones down.
func (r *rollout) step(ctx context.Context) error {
	if r.d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
		return r.recreate(ctx)
	}
	if err := r.ensureNew(ctx); err != nil {
		return err
	}
	if n := newReplicas(r.d, r.all(), *r.newRS.Spec.Replicas); n != *r.newRS.Spec.Replicas {
		return r.scale(ctx, r.newRS, n)
	}
	for i, n := range oldScaleDown(r.d, r.newRS, r.old) {
		if n > 0 {
			if err := r.scale(ctx, r.old[i], *r.old[i].Spec.Replicas-n); err != nil {
				return err
			}
		}
	}
	return nil
}

// recreate scales the old ReplicaSets to 0, waits for their pods to go,
// then scales the new one up.
func (r *rollout) recreate(ctx context.Context) error {
	waiting := false
	for _, rs := range r.old {
		if *rs.Spec.Replicas > 0 {
			if err := r.scale(ctx, rs, 0); err != nil {
				return err
			}
		}
		waiting = waiting || rs.Status.Replicas > 0
	}
	if waiting {
		return nil
	}
	if err := r.ensureNew(ctx); err != nil {
		return err
	}
	if *r.newRS.Spec.Replicas != *r.d.Spec.Replicas {
		return r.scale(ctx, r.newRS, *r.d.Spec.Replicas)
	}
	return nil
}

// scalePaused only scales, while the deployment is paused: the
// ReplicaSet that has replicas (the new one if none has) follows the
// deployment's replicas, if just one has.
func (r *rollout) scalePaused(ctx context.Context) error {
	var active []*appsv1.ReplicaSet
	for _, rs := range r.all() {
		if *rs.Spec.Replicas > 0 {
			active = append(active, rs)
		}
	}
	switch {
	case len(active) == 1 && *active[0].Spec.Replicas != *r.d.Spec.Replicas:
		return r.scale(ctx, active[0], *r.d.Spec.Replicas)
	case len(active) == 0 && r.newRS != nil && *r.d.Spec.Replicas > 0:
		return r.scale(ctx, r.newRS, *r.d.Spec.Replicas)
	}
	return nil
}

// scale sets rs's replicas, and the annotations Kubernetes keeps on it.
func (r *rollout) scale(ctx context.Context, rs *appsv1.ReplicaSet, n int32) error {
	surge, _ := fenceposts(r.d)
	from := *rs.Spec.Replicas
	rs.Spec.Replicas = &n
	setAnnotations(rs, map[string]string{
		desiredAnnotation: strconv.Itoa(int(*r.d.Spec.Replicas)),
		maxAnnotation:     strconv.Itoa(int(*r.d.Spec.Replicas + surge)),
	})
	updated, err := r.c.client.AppsV1().ReplicaSets(rs.Namespace).Update(ctx, rs, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("scale %s to %d: %w", rs.Name, n, err)
	}
	*rs = *updated
	r.scaled(rs.Name, from, n)
	if r.progress == "" {
		r.progress = "ReplicaSetUpdated"
	}
	return nil
}

// scaled records the deployment's ScalingReplicaSet event, as Kubernetes'
// deployment controller does.
func (r *rollout) scaled(rs string, from, to int32) {
	if from == to {
		return
	}
	dir := "up"
	if to < from {
		dir = "down"
	}
	r.c.events.Eventf(r.d, corev1.EventTypeNormal, reasonScalingReplicaSet, "Scaled %s replica set %s from %d to %d", dir, rs, from, to)
}

func setAnnotations(rs *appsv1.ReplicaSet, a map[string]string) {
	if rs.Annotations == nil {
		rs.Annotations = map[string]string{}
	}
	maps.Copy(rs.Annotations, a)
}

// copiedAnnotations are the deployment's annotations its ReplicaSets get:
// all but kubectl's and the controller's own.
func copiedAnnotations(d *appsv1.Deployment) map[string]string {
	out := map[string]string{}
	for k, v := range d.Annotations {
		switch k {
		case lastApplied, revisionAnnotation, historyAnnotation, desiredAnnotation, maxAnnotation:
		default:
			out[k] = v
		}
	}
	return out
}

// ensureNew makes the new ReplicaSet, or brings an old one with the
// template (a rollback) forward to the next revision; and sets the
// deployment's revision.
func (r *rollout) ensureNew(ctx context.Context) error {
	next := maxRevision(r.old) + 1
	if r.newRS != nil {
		if rev := revision(r.newRS); rev < next {
			a := copiedAnnotations(r.d)
			if rev > 0 {
				h := r.newRS.Annotations[historyAnnotation]
				if h != "" {
					h += ","
				}
				a[historyAnnotation] = h + strconv.FormatInt(rev, 10)
			}
			a[revisionAnnotation] = strconv.FormatInt(next, 10)
			setAnnotations(r.newRS, a)
			updated, err := r.c.client.AppsV1().ReplicaSets(r.d.Namespace).Update(ctx, r.newRS, metav1.UpdateOptions{})
			if err != nil {
				return err
			}
			r.newRS = updated
		}
		return r.setRevision(ctx, revision(r.newRS))
	}
	rs, err := r.create(ctx, next)
	if err != nil {
		return err
	}
	r.newRS, r.progress = rs, "NewReplicaSetCreated"
	return r.setRevision(ctx, next)
}

// create makes the new ReplicaSet at revision rev, named for its
// template's hash; another template's ReplicaSet having the name is a
// collision, counted in the deployment's status so the next name differs.
func (r *rollout) create(ctx context.Context, rev int64) (*appsv1.ReplicaSet, error) {
	hash := templateHash(&r.d.Spec.Template, r.d.Status.CollisionCount)
	tmpl := r.d.Spec.Template.DeepCopy()
	tmpl.Labels = withLabel(tmpl.Labels, hash)
	sel := r.d.Spec.Selector.DeepCopy()
	sel.MatchLabels = withLabel(sel.MatchLabels, hash)
	a := copiedAnnotations(r.d)
	a[revisionAnnotation] = strconv.FormatInt(rev, 10)
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: r.d.Name + "-" + hash, Namespace: r.d.Namespace, Labels: tmpl.Labels,
			Annotations: a, OwnerReferences: []metav1.OwnerReference{ownerRef(r.d, deployKind)}},
		Spec: appsv1.ReplicaSetSpec{Selector: sel, Template: *tmpl, MinReadySeconds: r.d.Spec.MinReadySeconds},
	}
	n := newReplicas(r.d, r.old, 0)
	if r.d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
		n = *r.d.Spec.Replicas
	}
	rs.Spec.Replicas = &n
	surge, _ := fenceposts(r.d)
	setAnnotations(rs, map[string]string{desiredAnnotation: strconv.Itoa(int(*r.d.Spec.Replicas)), maxAnnotation: strconv.Itoa(int(*r.d.Spec.Replicas + surge))})
	created, err := r.c.client.AppsV1().ReplicaSets(r.d.Namespace).Create(ctx, rs, metav1.CreateOptions{})
	if err == nil && n > 0 {
		r.scaled(rs.Name, 0, n)
	}
	if !apierrors.IsAlreadyExists(err) {
		return created, err
	}
	have, gerr := r.c.client.AppsV1().ReplicaSets(r.d.Namespace).Get(ctx, rs.Name, metav1.GetOptions{})
	if gerr != nil {
		return nil, gerr
	}
	if ref := metav1.GetControllerOf(have); ref != nil && ref.UID == r.d.UID && sameTemplate(&have.Spec.Template, &r.d.Spec.Template) {
		return nil, errStale // ours: the cache hasn't seen it yet
	}
	cc := int32(0)
	if r.d.Status.CollisionCount != nil {
		cc = *r.d.Status.CollisionCount
	}
	cc++
	r.d.Status.CollisionCount = &cc
	if _, err := r.c.client.AppsV1().Deployments(r.d.Namespace).UpdateStatus(ctx, r.d, metav1.UpdateOptions{}); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("replicaset %s has another template: collision %d", rs.Name, cc)
}

func withLabel(m map[string]string, hash string) map[string]string {
	out := maps.Clone(m)
	if out == nil {
		out = map[string]string{}
	}
	out[hashLabel] = hash
	return out
}

// setRevision writes the deployment's revision annotation, if it changed.
func (r *rollout) setRevision(ctx context.Context, rev int64) error {
	v := strconv.FormatInt(rev, 10)
	if r.d.Annotations[revisionAnnotation] == v {
		return nil
	}
	d := r.d.DeepCopy()
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	d.Annotations[revisionAnnotation] = v
	updated, err := r.c.client.AppsV1().Deployments(d.Namespace).Update(ctx, d, metav1.UpdateOptions{})
	if err != nil {
		return err
	}
	r.d = updated
	return nil
}

// cleanup deletes the oldest of the old ReplicaSets without pods, past the
// revision history limit.
func (r *rollout) cleanup(ctx context.Context) error {
	var idle []*appsv1.ReplicaSet
	for _, rs := range r.old {
		if *rs.Spec.Replicas == 0 && rs.Status.Replicas == 0 && rs.DeletionTimestamp == nil {
			idle = append(idle, rs)
		}
	}
	limit := int(*r.d.Spec.RevisionHistoryLimit)
	if len(idle) <= limit {
		return nil
	}
	slices.SortStableFunc(idle, func(a, b *appsv1.ReplicaSet) int { return int(revision(a) - revision(b)) })
	for _, rs := range idle[:len(idle)-limit] {
		uid := rs.UID
		err := r.c.client.AppsV1().ReplicaSets(rs.Namespace).Delete(ctx, rs.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
