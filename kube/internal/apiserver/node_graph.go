package apiserver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/store"
)

// objectCache holds one kind's objects in memory by namespace, kept from
// the store's watch, so the Node authorizer reads no store per request.
type objectCache struct {
	s    *Server
	res  *resource
	logf func(string, ...any)

	mu   sync.RWMutex
	byNS map[string]map[string]runtime.Object // namespace, then name
}

func newObjectCache(s *Server, res *resource, logf func(string, ...any)) *objectCache {
	return &objectCache{s: s, res: res, logf: logf, byNS: map[string]map[string]runtime.Object{}}
}

// list fills the cache and is the revision it read at.
func (c *objectCache) list() (int64, error) {
	l, err := c.s.st.List(c.res.prefix(""), store.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("list %s: %w", c.res.plural, err)
	}
	byNS := map[string]map[string]runtime.Object{}
	for _, kv := range l.Items {
		ns, name := c.split(kv.Key)
		obj, err := c.res.decodeStored(kv)
		if err != nil {
			c.logf("node authorizer: %v", err)
			continue
		}
		if byNS[ns] == nil {
			byNS[ns] = map[string]runtime.Object{}
		}
		byNS[ns][name] = obj
	}
	c.mu.Lock()
	c.byNS = byNS
	c.mu.Unlock()
	return l.Revision, nil
}

func (c *objectCache) split(key string) (ns, name string) {
	ns, name, _ = strings.Cut(strings.TrimPrefix(key, c.res.prefix("")), "/")
	return ns, name
}

// follow keeps the cache current from rev until ctx ends, listing again
// when the watch breaks.
func (c *objectCache) follow(ctx context.Context, rev int64) {
	for ctx.Err() == nil {
		if err := c.watch(ctx, rev); err != nil && ctx.Err() == nil {
			c.logf("node authorizer: watch %s: %v", c.res.plural, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(rbacRetry):
		}
		var err error
		if rev, err = c.list(); err != nil {
			c.logf("node authorizer: %v", err)
		}
	}
}

func (c *objectCache) watch(ctx context.Context, rev int64) error {
	events, err := c.s.st.Watch(ctx, c.res.prefix(""), rev)
	if err != nil {
		return err
	}
	for ev := range events {
		if ev.Err != nil {
			return ev.Err
		}
		c.apply(ev)
	}
	return nil
}

func (c *objectCache) apply(ev store.Event) {
	ns, name := c.split(ev.KV.Key)
	var obj runtime.Object
	if ev.Type != store.Deleted {
		var err error
		if obj, err = c.res.decodeStored(ev.KV); err != nil {
			c.logf("node authorizer: %v", err)
			return
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// copied, never changed in place: readers hold the old map
	objs := make(map[string]runtime.Object, len(c.byNS[ns])+1)
	for k, v := range c.byNS[ns] {
		objs[k] = v
	}
	if obj == nil {
		delete(objs, name)
	} else {
		objs[name] = obj
	}
	c.byNS[ns] = objs
}

// in is the cached objects of namespace ns.
func (c *objectCache) in(ns string) []runtime.Object {
	c.mu.RLock()
	objs := c.byNS[ns]
	c.mu.RUnlock()
	out := make([]runtime.Object, 0, len(objs))
	for _, o := range objs {
		out = append(out, o)
	}
	return out
}

// stored is namespace ns's objects read from the store: for a refusal
// the cache would give, in case it lags (a pod just bound).
func (c *objectCache) stored(ns string) []runtime.Object {
	l, err := c.s.st.List(c.res.prefix(ns), store.ListOptions{})
	if err != nil {
		return nil
	}
	out := make([]runtime.Object, 0, len(l.Items))
	for _, kv := range l.Items {
		if obj, err := c.res.decodeStored(kv); err == nil {
			out = append(out, obj)
		}
	}
	return out
}

// What a node's pods use, by kind.
const (
	refSecret = iota + 1
	refConfigMap
	refClaim
	refServiceAccount
)

// podUses is whether pod uses the object of kind (a ref* const) named
// name, in its namespace.
func podUses(p *corev1.Pod, kind int, name string) bool {
	found := false
	visitPodRefs(p, func(k int, n string) bool {
		found = k == kind && n == name
		return !found
	})
	return found
}

// visitPodRefs calls fn with each object pod names, until fn is false:
// its account, its volumes' secrets, config maps and claims, its
// containers' env and envFrom, and its image pull secrets.
func visitPodRefs(p *corev1.Pod, fn func(kind int, name string) bool) {
	more := func(kind int, name string) bool { return name == "" || fn(kind, name) }
	if !more(refServiceAccount, p.Spec.ServiceAccountName) {
		return
	}
	for _, s := range p.Spec.ImagePullSecrets {
		if !more(refSecret, s.Name) {
			return
		}
	}
	for _, v := range p.Spec.Volumes {
		if !visitVolumeRefs(p.Name, v, more) {
			return
		}
	}
	visitContainers(p, func(env []corev1.EnvVar, from []corev1.EnvFromSource) bool {
		return visitEnvRefs(env, from, more)
	})
}

func visitVolumeRefs(pod string, v corev1.Volume, more func(int, string) bool) bool {
	switch {
	case v.Secret != nil:
		return more(refSecret, v.Secret.SecretName)
	case v.ConfigMap != nil:
		return more(refConfigMap, v.ConfigMap.Name)
	case v.PersistentVolumeClaim != nil:
		return more(refClaim, v.PersistentVolumeClaim.ClaimName)
	case v.Ephemeral != nil:
		return more(refClaim, pod+"-"+v.Name) // the claim Kubernetes names for it
	case v.CSI != nil && v.CSI.NodePublishSecretRef != nil:
		return more(refSecret, v.CSI.NodePublishSecretRef.Name)
	case v.Projected != nil:
		for _, src := range v.Projected.Sources {
			if src.Secret != nil && !more(refSecret, src.Secret.Name) || src.ConfigMap != nil && !more(refConfigMap, src.ConfigMap.Name) {
				return false
			}
		}
	}
	return true
}

func visitContainers(p *corev1.Pod, fn func([]corev1.EnvVar, []corev1.EnvFromSource) bool) {
	for _, c := range p.Spec.InitContainers {
		if !fn(c.Env, c.EnvFrom) {
			return
		}
	}
	for _, c := range p.Spec.Containers {
		if !fn(c.Env, c.EnvFrom) {
			return
		}
	}
	for _, c := range p.Spec.EphemeralContainers {
		if !fn(c.Env, c.EnvFrom) {
			return
		}
	}
}

func visitEnvRefs(env []corev1.EnvVar, from []corev1.EnvFromSource, more func(int, string) bool) bool {
	for _, f := range from {
		if f.SecretRef != nil && !more(refSecret, f.SecretRef.Name) || f.ConfigMapRef != nil && !more(refConfigMap, f.ConfigMapRef.Name) {
			return false
		}
	}
	for _, e := range env {
		if e.ValueFrom == nil {
			continue
		}
		if r := e.ValueFrom.SecretKeyRef; r != nil && !more(refSecret, r.Name) {
			return false
		}
		if r := e.ValueFrom.ConfigMapKeyRef; r != nil && !more(refConfigMap, r.Name) {
			return false
		}
	}
	return true
}

// nodeGraph is what each node may read: what the pods bound to it use,
// and the TLS secrets of the Ingresses every node serves.
type nodeGraph struct {
	pods, ingresses *objectCache
}

// related is whether node may read the object of kind named ns/name.
func (g *nodeGraph) related(node string, kind int, ns, name string) bool {
	if g.relatedIn(node, kind, name, g.pods.in(ns), g.ingresses.in(ns)) {
		return true
	}
	return g.relatedIn(node, kind, name, g.pods.stored(ns), g.ingresses.stored(ns))
}

func (g *nodeGraph) relatedIn(node string, kind int, name string, pods, ingresses []runtime.Object) bool {
	for _, o := range pods {
		if p := o.(*corev1.Pod); p.Spec.NodeName == node && podUses(p, kind, name) {
			return true
		}
	}
	if kind != refSecret {
		return false
	}
	for _, o := range ingresses {
		for _, tls := range o.(*networkingv1.Ingress).Spec.TLS {
			if tls.SecretName == name {
				return true
			}
		}
	}
	return false
}
