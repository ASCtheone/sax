package controller

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// ownerIndex indexes dependents by their owners' UIDs.
const ownerIndex = "ownerUID"

func ownerUIDs(obj any) ([]string, error) {
	m := object(obj)
	if m == nil {
		return nil, nil
	}
	var uids []string
	for _, r := range m.GetOwnerReferences() {
		uids = append(uids, string(r.UID))
	}
	return uids, nil
}

// dependentKind is a kind the garbage collector deletes when its owners
// are gone.
type dependentKind struct {
	informer cache.SharedIndexInformer
	delete   func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error
	patch    func(ctx context.Context, ns, name string, data []byte) error
}

// ownerKind is a kind owners are looked up as: from the cache if it has
// one, else from the server.
type ownerKind struct {
	cached func(ns, name string) (metav1.Object, error)
	get    func(ctx context.Context, ns, name string) (metav1.Object, error)
}

// gc is the garbage collector: it deletes objects whose owners are all
// gone (background propagation), and drops references to owners that
// are gone while others remain.
type gc struct {
	dependents map[string]dependentKind // by plural
	owners     map[string]ownerKind     // by apiVersion/kind
	// custom is the custom resources' part, with a dynamic client
	custom *customGC
	*loop
}

func newGC(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*gc, error) {
	c := &gc{
		dependents: map[string]dependentKind{
			"replicasets": {
				informer: f.Apps().V1().ReplicaSets().Informer(),
				delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
					return client.AppsV1().ReplicaSets(ns).Delete(ctx, name, o)
				},
				patch: func(ctx context.Context, ns, name string, data []byte) error {
					_, err := client.AppsV1().ReplicaSets(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
					return err
				},
			},
			"endpointslices": {
				informer: f.Discovery().V1().EndpointSlices().Informer(),
				delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
					return client.DiscoveryV1().EndpointSlices(ns).Delete(ctx, name, o)
				},
				patch: func(ctx context.Context, ns, name string, data []byte) error {
					_, err := client.DiscoveryV1().EndpointSlices(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
					return err
				},
			},
			"controllerrevisions": {
				informer: f.Apps().V1().ControllerRevisions().Informer(),
				delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
					return client.AppsV1().ControllerRevisions(ns).Delete(ctx, name, o)
				},
				patch: func(ctx context.Context, ns, name string, data []byte) error {
					_, err := client.AppsV1().ControllerRevisions(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
					return err
				},
			},
			"jobs": {
				informer: f.Batch().V1().Jobs().Informer(),
				delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
					return client.BatchV1().Jobs(ns).Delete(ctx, name, o)
				},
				patch: func(ctx context.Context, ns, name string, data []byte) error {
					_, err := client.BatchV1().Jobs(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
					return err
				},
			},
			"persistentvolumeclaims": {
				informer: f.Core().V1().PersistentVolumeClaims().Informer(),
				delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
					return client.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, name, o)
				},
				patch: func(ctx context.Context, ns, name string, data []byte) error {
					_, err := client.CoreV1().PersistentVolumeClaims(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
					return err
				},
			},
			"pods": {
				informer: f.Core().V1().Pods().Informer(),
				delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
					return client.CoreV1().Pods(ns).Delete(ctx, name, o)
				},
				patch: func(ctx context.Context, ns, name string, data []byte) error {
					_, err := client.CoreV1().Pods(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
					return err
				},
			},
		},
		owners: ownerKinds(client, f),
	}
	c.loop = newLoop("garbage-collector", logf, c.sync)
	for plural, dk := range moreDependents(client, f) {
		c.dependents[plural] = dk
	}
	for plural, dk := range c.dependents {
		if err := dk.informer.AddIndexers(cache.Indexers{ownerIndex: ownerUIDs}); err != nil {
			return nil, err
		}
		if _, err := dk.informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    func(obj any) { c.dependent(plural, obj) },
			UpdateFunc: func(_, obj any) { c.dependent(plural, obj) },
			DeleteFunc: c.ownerGone,
		}); err != nil {
			return nil, err
		}
	}
	for _, owner := range []cache.SharedIndexInformer{f.Apps().V1().Deployments().Informer(), f.Core().V1().Services().Informer(),
		f.Batch().V1().CronJobs().Informer(), f.Apps().V1().DaemonSets().Informer(),
		f.Apps().V1().StatefulSets().Informer(), f.Core().V1().ReplicationControllers().Informer()} {
		if _, err := owner.AddEventHandler(cache.ResourceEventHandlerFuncs{DeleteFunc: c.ownerGone}); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func ownerKinds(client kubernetes.Interface, f informers.SharedInformerFactory) map[string]ownerKind {
	d, rs, pods := f.Apps().V1().Deployments().Lister(), f.Apps().V1().ReplicaSets().Lister(), f.Core().V1().Pods().Lister()
	svcs := f.Core().V1().Services().Lister()
	jobs, cron := f.Batch().V1().Jobs().Lister(), f.Batch().V1().CronJobs().Lister()
	sets, stateful := f.Apps().V1().DaemonSets().Lister(), f.Apps().V1().StatefulSets().Lister()
	return map[string]ownerKind{
		"apps/v1/StatefulSet": {
			cached: func(ns, name string) (metav1.Object, error) { return stateful.StatefulSets(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"apps/v1/DaemonSet": {
			cached: func(ns, name string) (metav1.Object, error) { return sets.DaemonSets(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"batch/v1/Job": {
			cached: func(ns, name string) (metav1.Object, error) { return jobs.Jobs(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"batch/v1/CronJob": {
			cached: func(ns, name string) (metav1.Object, error) { return cron.CronJobs(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.BatchV1().CronJobs(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"v1/Service": {
			cached: func(ns, name string) (metav1.Object, error) { return svcs.Services(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"apps/v1/Deployment": {
			cached: func(ns, name string) (metav1.Object, error) { return d.Deployments(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"apps/v1/ReplicaSet": {
			cached: func(ns, name string) (metav1.Object, error) { return rs.ReplicaSets(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.AppsV1().ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"v1/Pod": {
			cached: func(ns, name string) (metav1.Object, error) { return pods.Pods(ns).Get(name) },
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"v1/ReplicationController": {
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.CoreV1().ReplicationControllers(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
		"v1/ConfigMap": {
			get: func(ctx context.Context, ns, name string) (metav1.Object, error) {
				return client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
			},
		},
	}
}

// dependent queues obj if it has owners.
func (c *gc) dependent(plural string, obj any) {
	if m := object(obj); m != nil && len(m.GetOwnerReferences()) > 0 {
		key := m.GetName() // as the informer keys it
		if m.GetNamespace() != "" {
			key = m.GetNamespace() + "/" + key
		}
		c.q.Add(plural + "/" + key)
	}
}

// ownerGone queues the dependents of an object that was deleted.
func (c *gc) ownerGone(obj any) {
	m := object(obj)
	if m == nil {
		return
	}
	queue := func(plural string, dk dependentKind) {
		deps, err := dk.informer.GetIndexer().ByIndex(ownerIndex, string(m.GetUID()))
		if err != nil {
			return
		}
		for _, d := range deps {
			c.dependent(plural, d)
		}
	}
	for plural, dk := range c.dependents {
		queue(plural, dk)
	}
	if c.custom != nil {
		c.custom.each(queue)
	}
}

// dependentKind is a queue key's kind: a built-in plural, or a custom
// resource's (widgets.example.com).
func (c *gc) dependentKind(plural string) (dependentKind, bool) {
	if dk, ok := c.dependents[plural]; ok {
		return dk, true
	}
	if c.custom != nil {
		return c.custom.kind(plural)
	}
	return dependentKind{}, false
}

func (c *gc) sync(ctx context.Context, k string) error {
	plural, rest, _ := strings.Cut(k, "/")
	dk, ok := c.dependentKind(plural)
	if !ok {
		return nil
	}
	item, exists, err := dk.informer.GetIndexer().GetByKey(rest)
	if err != nil || !exists {
		return err
	}
	m := object(item)
	refs := m.GetOwnerReferences()
	var gone []types.UID
	for _, ref := range refs {
		present, err := c.ownerPresent(ctx, m.GetNamespace(), ref)
		if err != nil {
			return err
		}
		if !present {
			gone = append(gone, ref.UID)
		}
	}
	switch {
	case len(gone) == 0:
		return nil
	case len(gone) == len(refs):
		// only as the cache saw it: changed since (orphaned, say), it is
		// looked at again when the cache catches up
		uid, rv := m.GetUID(), m.GetResourceVersion()
		background := metav1.DeletePropagationBackground
		err := dk.delete(ctx, m.GetNamespace(), m.GetName(), metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv}, PropagationPolicy: &background})
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return nil
		}
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(refs), func(r metav1.OwnerReference) bool { return slices.Contains(gone, r.UID) })
	data, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"ownerReferences": kept, "uid": m.GetUID(), "resourceVersion": m.GetResourceVersion()}})
	if err != nil {
		return err
	}
	if err := dk.patch(ctx, m.GetNamespace(), m.GetName(), data); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// ownerPresent is whether ref's owner exists (the object by its name with
// its UID). An owner of a kind the collector doesn't know counts as
// present: it never deletes on a guess.
func (c *gc) ownerPresent(ctx context.Context, ns string, ref metav1.OwnerReference) (bool, error) {
	ok, known := c.owners[ref.APIVersion+"/"+ref.Kind]
	if !known && c.custom != nil {
		present, _, err := c.custom.ownerPresent(ctx, ns, ref)
		return present, err
	}
	if !known {
		return true, nil
	}
	if ok.cached != nil {
		if o, err := ok.cached(ns, ref.Name); err == nil && o.GetUID() == ref.UID {
			return true, nil
		}
	}
	// not in the cache (or another by its name): ask the server, which a
	// cache that is behind can't answer for
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	o, err := ok.get(ctx, ns, ref.Name)
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return o.GetUID() == ref.UID, nil
}

// compile-time checks that the listers' objects are metav1.Objects.
var (
	_ metav1.Object = (*appsv1.Deployment)(nil)
	_ metav1.Object = (*corev1.Pod)(nil)
)
