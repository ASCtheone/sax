package apiserver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/rbac"
	"github.com/asc/sax/kube/internal/store"
)

// rbacPrefix is where the four RBAC kinds are stored.
const rbacPrefix = "/registry/" + rbacv1.GroupName + "/"

// rbacRetry is the pause before the cache lists the store again, after
// its watch broke.
const rbacRetry = time.Second

// rbacCache holds the roles and bindings in memory, kept from the
// store's watch, so that authorizing a request reads no store (on
// Raft, every read would ask a quorum).
type rbacCache struct {
	s    *Server
	logf func(string, ...any)
	mu   sync.RWMutex
	// objs are the objects by kind (plural), then by namespace/name
	objs map[string]map[string]runtime.Object
}

func newRBACCache(s *Server, logf func(string, ...any)) *rbacCache {
	return &rbacCache{s: s, logf: logf, objs: map[string]map[string]runtime.Object{}}
}

// list fills the cache from the store and is the revision it read at.
func (c *rbacCache) list() (int64, error) {
	l, err := c.s.st.List(rbacPrefix, store.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("rbac: list the roles and bindings: %w", err)
	}
	objs := map[string]map[string]runtime.Object{}
	for _, kv := range l.Items {
		plural, id, obj, err := c.decode(kv)
		if err != nil {
			c.logf("rbac: %v", err)
			continue
		}
		if objs[plural] == nil {
			objs[plural] = map[string]runtime.Object{}
		}
		objs[plural][id] = obj
	}
	c.mu.Lock()
	c.objs = objs
	c.mu.Unlock()
	return l.Revision, nil
}

// decode is a stored RBAC object, its kind's plural and its
// namespace/name.
func (c *rbacCache) decode(kv store.KeyValue) (plural, id string, obj runtime.Object, err error) {
	plural, id, _ = strings.Cut(strings.TrimPrefix(kv.Key, rbacPrefix), "/")
	res := c.s.byGV[rbacv1.SchemeGroupVersion][plural]
	if res == nil {
		return "", "", nil, fmt.Errorf("%s: not an RBAC kind", kv.Key)
	}
	if !res.namespaced {
		id = "/" + id
	}
	obj, err = res.decodeStored(kv)
	return plural, id, obj, err
}

// follow keeps the cache current from revision rev until ctx ends,
// listing again whenever the watch breaks (compacted, or the store
// closed).
func (c *rbacCache) follow(ctx context.Context, rev int64) {
	for ctx.Err() == nil {
		if err := c.watch(ctx, rev); err != nil && ctx.Err() == nil {
			c.logf("rbac: watch the roles and bindings: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(rbacRetry):
		}
		var err error
		if rev, err = c.list(); err != nil {
			c.logf("%v", err)
		}
	}
}

func (c *rbacCache) watch(ctx context.Context, rev int64) error {
	events, err := c.s.st.Watch(ctx, rbacPrefix, rev)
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

func (c *rbacCache) apply(ev store.Event) {
	plural, id, obj, err := c.decode(ev.KV)
	if err != nil {
		c.logf("rbac: %v", err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kind := make(map[string]runtime.Object, len(c.objs[plural])+1)
	for k, v := range c.objs[plural] {
		kind[k] = v
	}
	if ev.Type == store.Deleted {
		delete(kind, id)
	} else {
		kind[id] = obj
	}
	c.objs[plural] = kind
}

// grant is a rule and where it comes from, for a decision's reason.
type grant struct {
	rule   rbacv1.PolicyRule
	source func() string
}

// visit calls fn with each rule who holds in namespace ns (cluster-wide
// ones, then ns's; ns "": cluster-wide only), until fn is false. It is
// whether fn stopped it.
func (c *rbacCache) visit(who rbac.Subject, ns string, fn func(grant) bool) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, obj := range c.objs["clusterrolebindings"] {
		b := obj.(*rbacv1.ClusterRoleBinding)
		if c.visitBinding(who, "ClusterRoleBinding", "", b.Name, b.RoleRef, b.Subjects, fn) {
			return true
		}
	}
	if ns == "" {
		return false
	}
	for _, obj := range c.objs["rolebindings"] {
		b := obj.(*rbacv1.RoleBinding)
		if b.Namespace == ns && c.visitBinding(who, "RoleBinding", ns, b.Name, b.RoleRef, b.Subjects, fn) {
			return true
		}
	}
	return false
}

func (c *rbacCache) visitBinding(who rbac.Subject, kind, ns, name string, ref rbacv1.RoleRef, subjects []rbacv1.Subject, fn func(grant) bool) bool {
	for _, subj := range subjects {
		if !rbac.AppliesTo(who, subj, ns) {
			continue
		}
		id := name
		if ns != "" {
			id = ns + "/" + name
		}
		source := func() string {
			return fmt.Sprintf("%s %q of %s %q to %s %q", kind, id, ref.Kind, ref.Name, subj.Kind, subj.Name)
		}
		for _, r := range c.rules(ref, ns) {
			if !fn(grant{rule: r, source: source}) {
				return true
			}
		}
		return false // the role's rules, once
	}
	return false
}

// rules is the rules of the role ref names (a Role in ns, or a
// ClusterRole); none for a role that doesn't exist. Call it with mu
// held.
func (c *rbacCache) rules(ref rbacv1.RoleRef, ns string) []rbacv1.PolicyRule {
	switch ref.Kind {
	case "ClusterRole":
		if r, ok := c.objs["clusterroles"]["/"+ref.Name].(*rbacv1.ClusterRole); ok {
			return r.Rules
		}
	case "Role":
		if r, ok := c.objs["roles"][ns+"/"+ref.Name].(*rbacv1.Role); ok {
			return r.Rules
		}
	}
	return nil
}

// role is the rules of the role a binding in ns names, and whether it
// exists.
func (c *rbacCache) role(ref rbacv1.RoleRef, ns string) ([]rbacv1.PolicyRule, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	id := "/" + ref.Name
	plural := "clusterroles"
	if ref.Kind == "Role" {
		id, plural = ns+"/"+ref.Name, "roles"
	}
	_, ok := c.objs[plural][id]
	return c.rules(ref, ns), ok
}
