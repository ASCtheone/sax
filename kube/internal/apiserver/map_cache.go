package apiserver

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"

	"github.com/asc/sax/kube/internal/store"
)

// mutatingPolicyPrefix is where mutating policies and their bindings are
// stored: mutatingadmissionpolicies/ and mutatingadmissionpolicybindings/
// share it.
const mutatingPolicyPrefix = "/registry/" + admissionregistrationv1.GroupName + "/mutatingadmissionpolic"

// mutatingPolicyCache holds the mutating policies, compiled, and their
// bindings, kept from the store's watch (as policyCache does for the
// validating ones).
type mutatingPolicyCache struct {
	s    *Server
	logf func(string, ...any)
	mu   sync.RWMutex
	// policies by name; bindings by name
	policies map[string]*compiledMutatingPolicy
	bindings map[string]*admissionregistrationv1.MutatingAdmissionPolicyBinding
}

func newMutatingPolicyCache(s *Server, logf func(string, ...any)) *mutatingPolicyCache {
	return &mutatingPolicyCache{s: s, logf: logf, policies: map[string]*compiledMutatingPolicy{},
		bindings: map[string]*admissionregistrationv1.MutatingAdmissionPolicyBinding{}}
}

// list fills the cache from the store and is the revision it read at.
func (c *mutatingPolicyCache) list() (int64, error) {
	l, err := c.s.st.List(mutatingPolicyPrefix, store.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("mutating admission policies: list: %w", err)
	}
	policies := map[string]*compiledMutatingPolicy{}
	bindings := map[string]*admissionregistrationv1.MutatingAdmissionPolicyBinding{}
	for _, kv := range l.Items {
		if err := c.put(policies, bindings, kv); err != nil {
			c.logf("mutating admission policies: %v", err)
		}
	}
	c.mu.Lock()
	c.policies, c.bindings = policies, bindings
	c.mu.Unlock()
	return l.Revision, nil
}

func (c *mutatingPolicyCache) put(policies map[string]*compiledMutatingPolicy,
	bindings map[string]*admissionregistrationv1.MutatingAdmissionPolicyBinding, kv store.KeyValue) error {
	plural, name, _ := strings.Cut(strings.TrimPrefix(kv.Key, "/registry/"+admissionregistrationv1.GroupName+"/"), "/")
	res := c.s.byGV[admissionGV][plural]
	if res == nil {
		return fmt.Errorf("%s: not a mutating policy or binding", kv.Key)
	}
	obj, err := res.decodeStored(kv)
	if err != nil {
		return err
	}
	switch o := obj.(type) {
	case *admissionregistrationv1.MutatingAdmissionPolicy:
		policies[name] = compileMutatingPolicy(o)
	case *admissionregistrationv1.MutatingAdmissionPolicyBinding:
		bindings[name] = o
	}
	return nil
}

// follow keeps the cache current from revision rev until ctx ends,
// listing again whenever the watch breaks.
func (c *mutatingPolicyCache) follow(ctx context.Context, rev int64) {
	for ctx.Err() == nil {
		if err := c.watch(ctx, rev); err != nil && ctx.Err() == nil {
			c.logf("mutating admission policies: watch: %v", err)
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

func (c *mutatingPolicyCache) watch(ctx context.Context, rev int64) error {
	events, err := c.s.st.Watch(ctx, mutatingPolicyPrefix, rev)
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
func (c *mutatingPolicyCache) apply(ev store.Event) {
	c.mu.RLock()
	policies, bindings := maps.Clone(c.policies), maps.Clone(c.bindings)
	c.mu.RUnlock()
	if ev.Type == store.Deleted {
		_, name, _ := strings.Cut(strings.TrimPrefix(ev.KV.Key, "/registry/"+admissionregistrationv1.GroupName+"/"), "/")
		if strings.Contains(ev.KV.Key, "bindings/") {
			delete(bindings, name)
		} else {
			delete(policies, name)
		}
	} else if err := c.put(policies, bindings, ev.KV); err != nil {
		c.logf("mutating admission policies: %v", err)
		return
	}
	c.mu.Lock()
	c.policies, c.bindings = policies, bindings
	c.mu.Unlock()
}

// boundMutatingPolicy is a policy and one of its bindings.
type boundMutatingPolicy struct {
	policy  *compiledMutatingPolicy
	binding *admissionregistrationv1.MutatingAdmissionPolicyBinding
}

// snapshot is every binding of a policy that exists, in the order
// Kubernetes invokes them: by policy name, then binding name.
func (c *mutatingPolicyCache) snapshot() []boundMutatingPolicy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []boundMutatingPolicy
	for _, b := range c.bindings {
		if p := c.policies[b.Spec.PolicyName]; p != nil {
			out = append(out, boundMutatingPolicy{policy: p, binding: b})
		}
	}
	slices.SortFunc(out, func(a, b boundMutatingPolicy) int {
		if c := strings.Compare(a.policy.policy.Name, b.policy.policy.Name); c != 0 {
			return c
		}
		return strings.Compare(a.binding.Name, b.binding.Name)
	})
	return out
}
