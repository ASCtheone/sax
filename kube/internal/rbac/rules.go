// Package rbac is Kubernetes' role-based access control, as far as it
// needs no server: whether a policy rule allows a request, whether a
// binding's subject is a user, and the bootstrap policy every cluster
// starts with. The API server keeps the roles and bindings.
package rbac

import (
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
)

// Request is what a request does, for matching rules: a resource
// request's verb, group, resource, subresource and name, or a
// non-resource request's verb and path.
type Request struct {
	ResourceRequest bool
	Verb            string
	APIGroup        string
	Resource        string
	Subresource     string
	Namespace, Name string
	Path            string
}

// RuleAllows is whether rule allows req, as Kubernetes' RBAC decides.
func RuleAllows(req Request, rule rbacv1.PolicyRule) bool {
	if !hasOrStar(rule.Verbs, req.Verb) {
		return false
	}
	if !req.ResourceRequest {
		return urlMatches(rule.NonResourceURLs, req.Path)
	}
	combined := req.Resource
	if req.Subresource != "" {
		combined += "/" + req.Subresource
	}
	return hasOrStar(rule.APIGroups, req.APIGroup) && resourceMatches(rule.Resources, combined, req.Subresource) &&
		(len(rule.ResourceNames) == 0 || slices.Contains(rule.ResourceNames, req.Name))
}

func hasOrStar(set []string, v string) bool {
	return slices.Contains(set, rbacv1.VerbAll) || slices.Contains(set, v)
}

// resourceMatches: "*" is every resource and subresource, "*/sub" a
// subresource of every resource; "res/*" is no wildcard, as in
// Kubernetes.
func resourceMatches(rules []string, combined, sub string) bool {
	for _, r := range rules {
		switch {
		case r == rbacv1.ResourceAll, r == combined:
			return true
		case sub != "" && r == "*/"+sub:
			return true
		}
	}
	return false
}

// urlMatches: "*" is every path, a trailing "*" a prefix.
func urlMatches(rules []string, path string) bool {
	for _, u := range rules {
		switch {
		case u == rbacv1.NonResourceAll, u == path:
			return true
		case strings.HasSuffix(u, "*") && strings.HasPrefix(path, strings.TrimSuffix(u, "*")):
			return true
		}
	}
	return false
}

// Subject is who asks: a user's name and groups.
type Subject struct {
	Name   string
	Groups []string
}

// ServiceAccountUser is a service account's user name.
func ServiceAccountUser(ns, name string) string {
	return "system:serviceaccount:" + ns + ":" + name
}

// AppliesTo is whether a binding's subject s is who; ns is the binding's
// namespace, a service account's when the subject names none.
func AppliesTo(who Subject, s rbacv1.Subject, ns string) bool {
	switch s.Kind {
	case rbacv1.UserKind:
		return who.Name == s.Name
	case rbacv1.GroupKind:
		return slices.Contains(who.Groups, s.Name)
	case rbacv1.ServiceAccountKind:
		if s.Namespace != "" {
			ns = s.Namespace
		}
		return ns != "" && who.Name == ServiceAccountUser(ns, s.Name)
	}
	return false
}
