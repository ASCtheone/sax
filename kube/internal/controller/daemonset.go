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
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
)

// daemonSets run a DaemonSet's pod on each node it selects, as
// kube-controller-manager's DaemonSet controller does, and roll template
// changes out node by node.
type daemonSets struct {
	client  kubernetes.Interface
	sets    appslisters.DaemonSetLister
	pods    corelisters.PodLister
	nodes   corelisters.NodeLister
	history history
	exp     *expectations
	now     func() time.Time
	logf    Logf
	events  record.EventRecorder
	*loop
}

func newDaemonSets(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*daemonSets, error) {
	c := &daemonSets{client: client, sets: f.Apps().V1().DaemonSets().Lister(), pods: f.Core().V1().Pods().Lister(),
		nodes: f.Core().V1().Nodes().Lister(), history: history{client, f.Apps().V1().ControllerRevisions().Lister()}, exp: newExpectations(now), now: now, logf: logf, events: discard}
	c.loop = newLoop("daemonset", logf, c.sync)
	if _, err := f.Apps().V1().DaemonSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.add,
		UpdateFunc: func(_, obj any) { c.add(obj) },
		DeleteFunc: func(obj any) { c.exp.forget(key(object(obj))) },
	}); err != nil {
		return nil, err
	}
	if _, err := f.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { c.podChanged(obj, true, false) },
		UpdateFunc: func(_, obj any) { c.podChanged(obj, false, false) },
		DeleteFunc: func(obj any) { c.podChanged(obj, false, true) },
	}); err != nil {
		return nil, err
	}
	all := func(any) { c.all() }
	_, err := f.Core().V1().Nodes().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: all, DeleteFunc: all,
		UpdateFunc: func(old, obj any) {
			o, n := old.(*corev1.Node), obj.(*corev1.Node)
			if !apiequality.Semantic.DeepEqual(o.Labels, n.Labels) || !apiequality.Semantic.DeepEqual(o.Spec.Taints, n.Spec.Taints) ||
				nodeReady(o) != nodeReady(n) || o.Spec.Unschedulable != n.Spec.Unschedulable {
				c.all()
			}
		},
	})
	return c, err
}

func (c *daemonSets) all() {
	sets, _ := c.sets.List(labels.Everything())
	for _, ds := range sets {
		c.add(ds)
	}
}

func (c *daemonSets) podChanged(obj any, added, deleted bool) {
	p := object(obj)
	if p == nil {
		return
	}
	ref := metav1.GetControllerOfNoCopy(p)
	if ref == nil || ref.Kind != dsKind.Kind || ref.APIVersion != dsKind.GroupVersion().String() {
		return
	}
	k := p.GetNamespace() + "/" + ref.Name
	if added || deleted {
		c.exp.observed(k, added)
	}
	c.q.Add(k)
}

// nodePods are a DaemonSet's pods on one node.
type nodePods struct {
	node         *corev1.Node
	run, stay    bool
	active, done []*corev1.Pod // done: failed or succeeded, to replace
}

func (c *daemonSets) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	ds, err := c.sets.DaemonSets(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	sel, err := metav1.LabelSelectorAsSelector(ds.Spec.Selector)
	if err != nil || sel.Empty() {
		return nil
	}
	all, err := c.pods.Pods(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	mine, claimErr := claim(ctx, ds, dsKind, sel, all, func(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (metav1.Object, error) {
		return c.client.CoreV1().Pods(ns).Patch(ctx, name, pt, data, o, sub...)
	}, func(ctx context.Context) (metav1.Object, error) {
		return c.client.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
	})
	if ds.DeletionTimestamp != nil {
		return claimErr
	}
	live := map[string]bool{}
	for _, p := range mine {
		live[ds.Name+"-"+p.Labels[dsHashLabel]] = true
	}
	cur, _, err := c.history.sync(ctx, historyOwner{obj: ds, kind: dsKind, template: &ds.Spec.Template, collisions: ds.Status.CollisionCount,
		limit: ds.Spec.RevisionHistoryLimit, collided: func(ctx context.Context, n int32) error {
			upd := ds.DeepCopy()
			upd.Status.CollisionCount = &n
			_, err := c.client.AppsV1().DaemonSets(ns).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
			return err
		}}, live)
	if err != nil {
		return err
	}
	hash := cur.Labels[revisionLabel]
	byNode, orphans, err := c.group(ds, mine)
	if err != nil {
		return err
	}
	var manageErr error
	if c.exp.satisfied(k) {
		manageErr = c.manage(ctx, k, ds, hash, byNode, orphans)
	}
	if err := c.updateStatus(ctx, ds, hash, byNode); err != nil {
		return err
	}
	if manageErr != nil {
		return manageErr
	}
	return claimErr
}

// group sorts the DaemonSet's pods by node; orphans are pods for nodes
// that are gone.
func (c *daemonSets) group(ds *appsv1.DaemonSet, pods []*corev1.Pod) (map[string]*nodePods, []*corev1.Pod, error) {
	nodes, err := c.nodes.List(labels.Everything())
	if err != nil {
		return nil, nil, err
	}
	byNode := map[string]*nodePods{}
	for _, n := range nodes {
		run, stay := placement(ds, n)
		byNode[n.Name] = &nodePods{node: n, run: run, stay: stay}
	}
	var orphans []*corev1.Pod
	for _, p := range pods {
		if p.DeletionTimestamp != nil {
			continue
		}
		np := byNode[podNode(p)]
		switch {
		case np == nil:
			orphans = append(orphans, p)
		case active(p):
			np.active = append(np.active, p)
		default:
			np.done = append(np.done, p)
		}
	}
	for _, np := range byNode {
		slices.SortStableFunc(np.active, func(a, b *corev1.Pod) int { return a.CreationTimestamp.Compare(b.CreationTimestamp.Time) })
	}
	return byNode, orphans, nil
}

// manage creates the pods missing on nodes, deletes those that shouldn't
// be there, and moves a rolling update on.
func (c *daemonSets) manage(ctx context.Context, k string, ds *appsv1.DaemonSet, hash string, byNode map[string]*nodePods, orphans []*corev1.Pod) error {
	var create []string
	del := orphans
	surge := surging(ds)
	for name, np := range byNode {
		del = append(del, np.done...) // finished daemon pods are replaced
		switch {
		case !np.stay:
			del = append(del, np.active...)
		case len(np.active) == 0 && np.run && len(np.done) == 0:
			create = append(create, name)
		case len(np.active) > 1 && !(surge && len(np.active) == 2 && isCurrent(np.active[0], hash) != isCurrent(np.active[1], hash)):
			del = append(del, np.active[1:]...) // keep the oldest
		}
	}
	if len(create) == 0 && len(del) == 0 && ds.Spec.UpdateStrategy.Type == appsv1.RollingUpdateDaemonSetStrategyType {
		create, del = c.rollingUpdate(ds, hash, byNode)
	}
	return c.apply(ctx, k, ds, hash, create, del)
}

func isCurrent(p *corev1.Pod, hash string) bool { return p.Labels[dsHashLabel] == hash }

func surging(ds *appsv1.DaemonSet) bool {
	ru := ds.Spec.UpdateStrategy.RollingUpdate
	if ru == nil || ru.MaxSurge == nil {
		return false
	}
	n, _ := intstr.GetScaledValueFromIntOrPercent(ru.MaxSurge, 100, true)
	return n > 0
}

// rollingUpdate is the next step of a rolling update: without surge, old
// pods deleted (unavailable ones first) while at most maxUnavailable
// nodes lack an available pod; with surge, new pods started beside old
// ones on up to maxSurge nodes, the old deleted once the new is available.
func (c *daemonSets) rollingUpdate(ds *appsv1.DaemonSet, hash string, byNode map[string]*nodePods) (create []string, del []*corev1.Pod) {
	ru := ds.Spec.UpdateStrategy.RollingUpdate
	desired := 0
	for _, np := range byNode {
		if np.run {
			desired++
		}
	}
	now := c.now()
	avail := func(p *corev1.Pod) bool { ok, _ := available(p, ds.Spec.MinReadySeconds, now); return ok }
	if surging(ds) {
		maxSurge, _ := intstr.GetScaledValueFromIntOrPercent(ru.MaxSurge, desired, true)
		var oldOnly []string
		for _, name := range sortedNodes(byNode) {
			np := byNode[name]
			if len(np.active) == 2 { // old beside new
				maxSurge--
				for _, p := range np.active {
					if !isCurrent(p, hash) && slices.ContainsFunc(np.active, func(n *corev1.Pod) bool { return isCurrent(n, hash) && avail(n) }) {
						del = append(del, p)
					}
				}
			} else if len(np.active) == 1 && !isCurrent(np.active[0], hash) && np.run {
				if !avail(np.active[0]) {
					del = append(del, np.active[0]) // nothing to keep available
				} else {
					oldOnly = append(oldOnly, name)
				}
			}
		}
		return oldOnly[:max(0, min(len(oldOnly), maxSurge))], del
	}
	maxUnavailable, _ := intstr.GetScaledValueFromIntOrPercent(ru.MaxUnavailable, desired, true)
	unavailable := 0
	var oldAvailable []*corev1.Pod
	for _, name := range sortedNodes(byNode) {
		np := byNode[name]
		if !np.run {
			continue
		}
		if len(np.active) == 0 || !avail(np.active[0]) {
			unavailable++
			if len(np.active) > 0 && !isCurrent(np.active[0], hash) {
				del = append(del, np.active[0])
			}
		} else if !isCurrent(np.active[0], hash) {
			oldAvailable = append(oldAvailable, np.active[0])
		}
	}
	for _, p := range oldAvailable {
		if unavailable >= maxUnavailable {
			break
		}
		del = append(del, p)
		unavailable++
	}
	return nil, del
}

func sortedNodes(byNode map[string]*nodePods) []string {
	names := make([]string, 0, len(byNode))
	for n := range byNode {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func (c *daemonSets) apply(ctx context.Context, k string, ds *appsv1.DaemonSet, hash string, create []string, del []*corev1.Pod) error {
	create = create[:min(len(create), burst)]
	c.exp.expect(k, len(create), len(del))
	var errs []error
	for _, node := range create {
		p, err := c.client.CoreV1().Pods(ds.Namespace).Create(ctx, daemonPod(ds, node, hash), metav1.CreateOptions{})
		if err != nil {
			c.exp.observed(k, true)
			c.events.Eventf(ds, corev1.EventTypeWarning, reasonFailedCreate, "Error creating: %v", err)
			errs = append(errs, fmt.Errorf("create a pod for %s: %w", node, err))
			continue
		}
		c.events.Eventf(ds, corev1.EventTypeNormal, reasonSuccessfulCreate, "Created pod: %s", p.Name)
	}
	for _, p := range del {
		uid := p.UID
		if err := c.client.CoreV1().Pods(ds.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil {
			c.exp.observed(k, false)
			if !apierrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("delete pod %s: %w", p.Name, err))
			}
			continue
		}
		c.events.Eventf(ds, corev1.EventTypeNormal, reasonSuccessfulDelete, "Deleted pod: %s", p.Name)
	}
	if len(errs) > 0 {
		return fmt.Errorf("daemonset %s: %v", k, errs)
	}
	return nil
}

func (c *daemonSets) updateStatus(ctx context.Context, ds *appsv1.DaemonSet, hash string, byNode map[string]*nodePods) error {
	st := ds.Status.DeepCopy()
	st.ObservedGeneration = ds.Generation
	var desired, current, misscheduled, ready, availableN, updated int32
	now := c.now()
	var wait time.Duration
	for _, np := range byNode {
		if !np.run {
			if len(np.active) > 0 {
				misscheduled++
			}
			continue
		}
		desired++
		if len(np.active) == 0 {
			continue
		}
		current++
		if slices.ContainsFunc(np.active, func(p *corev1.Pod) bool { return isCurrent(p, hash) }) {
			updated++
		}
		isReady, isAvailable := false, false
		for _, p := range np.active {
			if _, ok := readySince(p); ok {
				isReady = true
			}
			ok, w := available(p, ds.Spec.MinReadySeconds, now)
			isAvailable = isAvailable || ok
			if w > 0 && (wait == 0 || w < wait) {
				wait = w
			}
		}
		if isReady {
			ready++
		}
		if isAvailable {
			availableN++
		}
	}
	if wait > 0 {
		c.q.AddAfter(key(ds), wait)
	}
	st.DesiredNumberScheduled, st.CurrentNumberScheduled, st.NumberMisscheduled = desired, current, misscheduled
	st.NumberReady, st.NumberAvailable, st.UpdatedNumberScheduled = ready, availableN, updated
	st.NumberUnavailable = desired - availableN
	if apiequality.Semantic.DeepEqual(st, &ds.Status) {
		return nil
	}
	upd := ds.DeepCopy()
	upd.Status = *st
	_, err := c.client.AppsV1().DaemonSets(ds.Namespace).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
	return err
}
