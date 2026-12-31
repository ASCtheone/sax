package apiserver

import (
	"context"
	"slices"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/asc/sax/kube/internal/rbac"
)

// rbacAuthorizer is Kubernetes' RBAC: a request is allowed when a rule
// of a role bound to its user allows it. The superusers' group is
// always allowed, as Kubernetes' privileged group is, so that the admin
// and the controllers never depend on a binding.
type rbacAuthorizer struct{ cache *rbacCache }

func (a *rbacAuthorizer) Authorize(_ context.Context, at Attributes) (Decision, string, error) {
	if slices.Contains(at.User.Groups, GroupMasters) {
		return DecisionAllow, "RBAC: the superusers' group " + GroupMasters, nil
	}
	req := rbacRequest(at)
	reason := ""
	a.cache.visit(subjectOf(at.User), at.Namespace, func(g grant) bool {
		if rbac.RuleAllows(req, g.rule) {
			reason = "RBAC: allowed by " + g.source()
			return false
		}
		return true
	})
	if reason != "" {
		return DecisionAllow, reason, nil
	}
	return DecisionNoOpinion, "", nil
}

// rulesFor is every rule u holds in namespace ns (and cluster-wide),
// for escalation checks and rules reviews.
func (a *rbacAuthorizer) rulesFor(u User, ns string) []rbacv1.PolicyRule {
	var out []rbacv1.PolicyRule
	a.cache.visit(subjectOf(u), ns, func(g grant) bool {
		out = append(out, g.rule)
		return true
	})
	return out
}

func subjectOf(u User) rbac.Subject { return rbac.Subject{Name: u.Name, Groups: u.Groups} }

func rbacRequest(at Attributes) rbac.Request {
	return rbac.Request{ResourceRequest: at.ResourceRequest, Verb: at.Verb, APIGroup: at.APIGroup, Resource: at.Resource,
		Subresource: at.Subres, Namespace: at.Namespace, Name: at.Name, Path: at.Path}
}

// EnableRBAC turns role-based access control on (before the server
// serves): it reconciles the bootstrap roles and bindings, then
// authorizes every request by the roles and bindings, which it follows
// until ctx ends, and checks that writes to them escalate no one.
func (s *Server) EnableRBAC(ctx context.Context, logf func(string, ...any)) error {
	if err := s.reconcileBootstrapPolicy(); err != nil {
		return err
	}
	cache := newRBACCache(s, logf)
	rev, err := cache.list()
	if err != nil {
		return err
	}
	go cache.follow(ctx, rev)
	authz := &rbacAuthorizer{cache: cache}
	// as Kubernetes: Node, then RBAC
	if err := s.enableNodeAuthorization(ctx, authz, logf); err != nil {
		return err
	}
	s.AddAdmitter(escalationCheck{s: s, authz: authz})
	return nil
}
