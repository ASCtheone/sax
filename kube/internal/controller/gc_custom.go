package controller

import (
	"context"
	"fmt"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// typedClient is what the collector needs of a typed client.
type typedClient[T any] interface {
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error
	Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (T, error)
}

// typedDependent is a built-in kind as a dependent kind.
func typedDependent[T any](inf cache.SharedIndexInformer, client func(ns string) typedClient[T]) dependentKind {
	return dependentKind{
		informer: inf,
		delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
			return client(ns).Delete(ctx, name, o)
		},
		patch: func(ctx context.Context, ns, name string, data []byte) error {
			_, err := client(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
			return err
		},
	}
}

// moreDependents are the built-in kinds operators commonly own (a custom
// resource's Deployment, Service, ConfigMap or Secret), collected too.
func moreDependents(client kubernetes.Interface, f informers.SharedInformerFactory) map[string]dependentKind {
	core, apps := client.CoreV1(), client.AppsV1()
	return map[string]dependentKind{
		"configmaps": typedDependent(f.Core().V1().ConfigMaps().Informer(), func(ns string) typedClient[*corev1.ConfigMap] { return core.ConfigMaps(ns) }),
		"secrets":    typedDependent(f.Core().V1().Secrets().Informer(), func(ns string) typedClient[*corev1.Secret] { return core.Secrets(ns) }),
		"services":   typedDependent(f.Core().V1().Services().Informer(), func(ns string) typedClient[*corev1.Service] { return core.Services(ns) }),
		"deployments": typedDependent(f.Apps().V1().Deployments().Informer(), func(ns string) typedClient[*appsv1.Deployment] {
			return apps.Deployments(ns)
		}),
		"statefulsets": typedDependent(f.Apps().V1().StatefulSets().Informer(), func(ns string) typedClient[*appsv1.StatefulSet] {
			return apps.StatefulSets(ns)
		}),
		"daemonsets": typedDependent(f.Apps().V1().DaemonSets().Informer(), func(ns string) typedClient[*appsv1.DaemonSet] {
			return apps.DaemonSets(ns)
		}),
		"cronjobs": typedDependent(f.Batch().V1().CronJobs().Informer(), func(ns string) typedClient[*batchv1.CronJob] {
			return client.BatchV1().CronJobs(ns)
		}),
		// the agent's, owned by their pods
		"podcertificaterequests": typedDependent(f.Certificates().V1().PodCertificateRequests().Informer(),
			func(ns string) typedClient[*certificatesv1.PodCertificateRequest] {
				return client.CertificatesV1().PodCertificateRequests(ns)
			}),
	}
}

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// customGC is the collector's part for custom resources: it follows the
// CRDs, and for each an informer on its objects, as dependents (of any
// kind) and owners (of any kind).
type customGC struct {
	gc  *gc
	dyn dynamic.Interface
	ctx context.Context
	crd cache.SharedIndexInformer

	mu sync.Mutex
	// kinds is each CRD's informer, by its resource (widgets.example.com)
	kinds map[string]*customDependent
	// owners maps apiVersion/kind to resource, for every CRD seen: kept
	// after a CRD goes, so its objects' dependents are found ownerless
	owners map[string]customOwner
}

type customDependent struct {
	dependentKind
	gvr  schema.GroupVersionResource
	stop context.CancelFunc
}

type customOwner struct {
	gvr        schema.GroupVersionResource
	namespaced bool
	key        string // the informer's, in kinds
}

func newCustomGC(g *gc, dyn dynamic.Interface) *customGC {
	return &customGC{gc: g, dyn: dyn, kinds: map[string]*customDependent{}, owners: map[string]customOwner{},
		crd: dynamicinformer.NewFilteredDynamicInformer(dyn, crdGVR, "", 0, cache.Indexers{}, nil).Informer()}
}

// start follows the CRDs until ctx ends, and waits for their first list.
func (c *customGC) start(ctx context.Context) error {
	c.ctx = ctx
	if _, err := c.crd.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.crdChanged,
		UpdateFunc: func(_, obj any) { c.crdChanged(obj) },
		DeleteFunc: c.crdGone,
	}); err != nil {
		return err
	}
	go c.crd.Run(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), c.crd.HasSynced) {
		return fmt.Errorf("the custom resource definitions' cache didn't sync")
	}
	return nil
}

// crdInfo is what the collector needs of a CRD: the resource it serves
// (at its first served version) and the kinds its owners name.
func crdInfo(obj any) (key string, gvr schema.GroupVersionResource, namespaced bool, kinds []string, ok bool) {
	u, isU := obj.(*unstructured.Unstructured)
	if !isU {
		return "", gvr, false, nil, false
	}
	group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
	plural, _, _ := unstructured.NestedString(u.Object, "status", "acceptedNames", "plural")
	kind, _, _ := unstructured.NestedString(u.Object, "status", "acceptedNames", "kind")
	scope, _, _ := unstructured.NestedString(u.Object, "spec", "scope")
	versions, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	if plural == "" || kind == "" {
		return "", gvr, false, nil, false // not served (yet)
	}
	for _, v := range versions {
		m, _ := v.(map[string]any)
		name, _ := m["name"].(string)
		if served, _ := m["served"].(bool); served {
			kinds = append(kinds, group+"/"+name+"/"+kind)
			if gvr.Version == "" {
				gvr = schema.GroupVersionResource{Group: group, Version: name, Resource: plural}
			}
		}
	}
	return plural + "." + group, gvr, scope == "Namespaced", kinds, gvr.Version != ""
}

// crdChanged starts an informer on a served CRD's objects.
func (c *customGC) crdChanged(obj any) {
	key, gvr, namespaced, kinds, ok := crdInfo(obj)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range kinds {
		c.owners[k] = customOwner{gvr: gvr, namespaced: namespaced, key: key}
	}
	if cur, ok := c.kinds[key]; ok && cur.gvr == gvr {
		return
	} else if ok {
		cur.stop()
	}
	d, err := c.dependent(key, gvr)
	if err != nil {
		c.gc.logf("garbage collector: %s: %v", key, err)
		return
	}
	c.kinds[key] = d
}

// dependent makes and runs the informer on gvr's objects.
func (c *customGC) dependent(key string, gvr schema.GroupVersionResource) (*customDependent, error) {
	inf := dynamicinformer.NewFilteredDynamicInformer(c.dyn, gvr, "", 0, cache.Indexers{ownerIndex: ownerUIDs}, nil).Informer()
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { c.gc.dependent(key, obj) },
		UpdateFunc: func(_, obj any) { c.gc.dependent(key, obj) },
		DeleteFunc: c.gc.ownerGone,
	}); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(c.ctx)
	go inf.Run(ctx.Done())
	res := c.dyn.Resource(gvr)
	return &customDependent{gvr: gvr, stop: stop, dependentKind: dependentKind{
		informer: inf,
		delete: func(ctx context.Context, ns, name string, o metav1.DeleteOptions) error {
			return res.Namespace(ns).Delete(ctx, name, o)
		},
		patch: func(ctx context.Context, ns, name string, data []byte) error {
			_, err := res.Namespace(ns).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
			return err
		},
	}}, nil
}

// crdGone stops the informer on a deleted CRD's objects; the owners map
// keeps its kinds.
func (c *customGC) crdGone(obj any) {
	if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = t.Obj
	}
	key, _, _, _, ok := crdInfo(obj)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.kinds[key]; ok {
		d.stop()
		delete(c.kinds, key)
	}
}

// kind is the dependent kind of a custom resource key.
func (c *customGC) kind(key string) (dependentKind, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.kinds[key]
	if !ok {
		return dependentKind{}, false
	}
	return d.dependentKind, true
}

// each calls f with every custom dependent kind.
func (c *customGC) each(f func(key string, dk dependentKind)) {
	c.mu.Lock()
	kinds := make(map[string]dependentKind, len(c.kinds))
	for k, d := range c.kinds {
		kinds[k] = d.dependentKind
	}
	c.mu.Unlock()
	for k, dk := range kinds {
		f(k, dk)
	}
}

// ownerPresent is whether ref's owner, a custom resource, exists; known
// is false for a kind no CRD has served.
func (c *customGC) ownerPresent(ctx context.Context, ns string, ref metav1.OwnerReference) (present, known bool, err error) {
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil {
		return true, false, nil
	}
	c.mu.Lock()
	o, known := c.owners[gv.Group+"/"+gv.Version+"/"+ref.Kind]
	d := c.kinds[o.key]
	c.mu.Unlock()
	if !known {
		return true, false, nil
	}
	if !o.namespaced {
		ns = ""
	}
	if d != nil {
		k := ref.Name
		if ns != "" {
			k = ns + "/" + ref.Name
		}
		if item, ok, _ := d.informer.GetIndexer().GetByKey(k); ok && object(item).GetUID() == ref.UID {
			return true, true, nil
		}
	}
	u, err := c.dyn.Resource(o.gvr).Namespace(ns).Get(ctx, ref.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return false, true, nil
	case err != nil:
		return false, true, err
	}
	return u.GetUID() == ref.UID, true, nil
}
