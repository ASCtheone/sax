package apiserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"

	"github.com/asc/sax/kube/internal/store"
)

// policyPrefix is where both policies and their bindings are stored:
// validatingadmissionpolicies/ and validatingadmissionpolicybindings/
// share it (and nothing else of the group does).
const policyPrefix = "/registry/" + admissionregistrationv1.GroupName + "/validatingadmissionpolic"

// policyRetry is the pause before the cache lists again, after its
// watch broke.
const policyRetry = time.Second

// policyCache holds the policies, compiled, and the bindings, kept from
// the store's watch, so that a write reads no store to find them.
type policyCache struct {
	s    *Server
	logf func(string, ...any)
	mu   sync.RWMutex
	// policies by name; bindings by name
	policies map[string]*compiledPolicy
	bindings map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding
}

func newPolicyCache(s *Server, logf func(string, ...any)) *policyCache {
	return &policyCache{s: s, logf: logf, policies: map[string]*compiledPolicy{},
		bindings: map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding{}}
}

// list fills the cache from the store and is the revision it read at.
func (c *policyCache) list() (int64, error) {
	l, err := c.s.st.List(policyPrefix, store.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("admission policies: list: %w", err)
	}
	policies := map[string]*compiledPolicy{}
	bindings := map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
	for _, kv := range l.Items {
		if err := c.put(policies, bindings, kv); err != nil {
			c.logf("admission policies: %v", err)
		}
	}
	c.mu.Lock()
	c.policies, c.bindings = policies, bindings
	c.mu.Unlock()
	return l.Revision, nil
}

// put decodes a stored policy (compiling it) or binding into the maps.
func (c *policyCache) put(policies map[string]*compiledPolicy, bindings map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding, kv store.KeyValue) error {
	plural, name, _ := strings.Cut(strings.TrimPrefix(kv.Key, "/registry/"+admissionregistrationv1.GroupName+"/"), "/")
	res := c.s.byGV[admissionGV][plural]
	if res == nil {
		return fmt.Errorf("%s: not a policy or binding", kv.Key)
	}
	obj, err := res.decodeStored(kv)
	if err != nil {
		return err
	}
	switch o := obj.(type) {
	case *admissionregistrationv1.ValidatingAdmissionPolicy:
		policies[name] = compilePolicy(o)
	case *admissionregistrationv1.ValidatingAdmissionPolicyBinding:
		bindings[name] = o
	}
	return nil
}

// follow keeps the cache current from revision rev until ctx ends,
// listing again whenever the watch breaks.
func (c *policyCache) follow(ctx context.Context, rev int64) {
	for ctx.Err() == nil {
		if err := c.watch(ctx, rev); err != nil && ctx.Err() == nil {
			c.logf("admission policies: watch: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(policyRetry):
		}
		var err error
		if rev, err = c.list(); err != nil {
			c.logf("%v", err)
		}
	}
}

func (c *policyCache) watch(ctx context.Context, rev int64) error {
	events, err := c.s.st.Watch(ctx, policyPrefix, rev)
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

// apply changes copies of the maps, so that readers keep theirs.
func (c *policyCache) apply(ev store.Event) {
	c.mu.RLock()
	policies, bindings := clonePolicies(c.policies), cloneBindings(c.bindings)
	c.mu.RUnlock()
	if ev.Type == store.Deleted {
		_, name, _ := strings.Cut(strings.TrimPrefix(ev.KV.Key, "/registry/"+admissionregistrationv1.GroupName+"/"), "/")
		if strings.Contains(ev.KV.Key, "bindings/") {
			delete(bindings, name)
		} else {
			delete(policies, name)
		}
	} else if err := c.put(policies, bindings, ev.KV); err != nil {
		c.logf("admission policies: %v", err)
		return
	}
	c.mu.Lock()
	c.policies, c.bindings = policies, bindings
	c.mu.Unlock()
}

func clonePolicies(m map[string]*compiledPolicy) map[string]*compiledPolicy {
	out := make(map[string]*compiledPolicy, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneBindings(m map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding) map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding {
	out := make(map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// boundPolicy is a policy and its bindings.
type boundPolicy struct {
	policy   *compiledPolicy
	bindings []*admissionregistrationv1.ValidatingAdmissionPolicyBinding
}

// snapshot is every policy with at least one binding, by name; a binding
// of a policy that doesn't exist does nothing.
func (c *policyCache) snapshot() []boundPolicy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	byPolicy := map[string][]*admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
	for _, b := range c.bindings {
		byPolicy[b.Spec.PolicyName] = append(byPolicy[b.Spec.PolicyName], b)
	}
	var out []boundPolicy
	for name, bs := range byPolicy {
		p := c.policies[name]
		if p == nil {
			continue
		}
		slices.SortFunc(bs, func(a, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) int {
			return strings.Compare(a.Name, b.Name)
		})
		out = append(out, boundPolicy{policy: p, bindings: bs})
	}
	slices.SortFunc(out, func(a, b boundPolicy) int { return strings.Compare(a.policy.policy.Name, b.policy.policy.Name) })
	return out
}
