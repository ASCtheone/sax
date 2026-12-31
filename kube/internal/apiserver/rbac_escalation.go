package apiserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/component-helpers/auth/rbac/validation"
)

// escalationCheck is Kubernetes' escalation prevention, as admission: a
// user may write a role only with rules they hold themselves (or with
// the escalate verb on it), and bind a role only if they hold its rules
// (or have the bind verb on it). Superusers may do anything.
type escalationCheck struct {
	s     *Server
	authz *rbacAuthorizer
}

func (escalationCheck) Mutate(context.Context, AdmissionRequest) (runtime.Object, error) {
	return nil, nil
}

func (e escalationCheck) Validate(ctx context.Context, req AdmissionRequest) error {
	if req.Kind.Group != rbacv1.GroupName || req.Operation == OpDelete || slices.Contains(req.User.Groups, GroupMasters) {
		return nil
	}
	switch obj := req.Object.(type) {
	case *rbacv1.Role:
		return e.checkRole(ctx, req, "roles", obj.Rules, nil)
	case *rbacv1.ClusterRole:
		return e.checkRole(ctx, req, "clusterroles", obj.Rules, obj.AggregationRule)
	case *rbacv1.RoleBinding:
		return e.checkBinding(ctx, req, "rolebindings", obj.RoleRef)
	case *rbacv1.ClusterRoleBinding:
		return e.checkBinding(ctx, req, "clusterrolebindings", obj.RoleRef)
	}
	return nil
}

func (e escalationCheck) checkRole(ctx context.Context, req AdmissionRequest, plural string, rules []rbacv1.PolicyRule, agg *rbacv1.AggregationRule) error {
	if e.may(ctx, req.User, "escalate", plural, req.Namespace, req.Name) {
		return nil
	}
	gr := schema.GroupResource{Group: rbacv1.GroupName, Resource: plural}
	if agg != nil {
		return apierrors.NewForbidden(gr, req.Name, errors.New("must have cluster-admin privileges to use an aggregationRule"))
	}
	return e.covered(req, gr, rules)
}

func (e escalationCheck) checkBinding(ctx context.Context, req AdmissionRequest, plural string, ref rbacv1.RoleRef) error {
	refPlural := "clusterroles"
	if ref.Kind == "Role" {
		refPlural = "roles"
	}
	if e.may(ctx, req.User, "bind", refPlural, req.Namespace, ref.Name) {
		return nil
	}
	gr := schema.GroupResource{Group: rbacv1.GroupName, Resource: plural}
	rules, ok := e.authz.cache.role(ref, req.Namespace)
	if !ok {
		return apierrors.NewForbidden(gr, req.Name, fmt.Errorf("%s %q not found", strings.ToLower(ref.Kind), ref.Name))
	}
	return e.covered(req, gr, rules)
}

// covered refuses rules the user doesn't hold, in the object's
// namespace (cluster-wide for a cluster object).
func (e escalationCheck) covered(req AdmissionRequest, gr schema.GroupResource, rules []rbacv1.PolicyRule) error {
	ok, missing := validation.Covers(e.authz.rulesFor(req.User, req.Namespace), rules)
	if ok {
		return nil
	}
	var b strings.Builder
	for _, r := range missing {
		b.WriteString("\n" + r.String())
	}
	return apierrors.NewForbidden(gr, req.Name, fmt.Errorf("user %q (groups=%q) is attempting to grant RBAC permissions not currently held:%s",
		req.User.Name, req.User.Groups, b.String()))
}

// may is whether u may do verb on the RBAC object ns/name.
func (e escalationCheck) may(ctx context.Context, u User, verb, plural, ns, name string) bool {
	d, _, err := e.authz.Authorize(ctx, Attributes{User: u, Verb: verb, APIGroup: rbacv1.GroupName, APIVersion: "v1",
		Resource: plural, Namespace: ns, Name: name, ResourceRequest: true})
	return err == nil && d == DecisionAllow
}
