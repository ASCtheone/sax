package rbac

import (
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

func rule(verbs, groups, resources, names []string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{Verbs: verbs, APIGroups: groups, Resources: resources, ResourceNames: names}
}

func urls(verbs []string, u ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{Verbs: verbs, NonResourceURLs: u}
}

func s(v ...string) []string { return v }

// Cases after Kubernetes' plugin/pkg/auth/authorizer/rbac tests.
func TestRuleAllows(t *testing.T) {
	pods := Request{ResourceRequest: true, Verb: "get", Resource: "pods", Namespace: "ns", Name: "p"}
	podLog := Request{ResourceRequest: true, Verb: "get", Resource: "pods", Subresource: "log", Namespace: "ns", Name: "p"}
	deploy := Request{ResourceRequest: true, Verb: "update", APIGroup: "apps", Resource: "deployments", Subresource: "scale", Name: "d"}
	create := Request{ResourceRequest: true, Verb: "create", Resource: "configmaps", Namespace: "ns"}
	tests := []struct {
		name string
		rule rbacv1.PolicyRule
		req  Request
		want bool
	}{
		{"exact", rule(s("get"), s(""), s("pods"), nil), pods, true},
		{"star verb", rule(s("*"), s(""), s("pods"), nil), pods, true},
		{"other verb", rule(s("list", "watch"), s(""), s("pods"), nil), pods, false},
		{"star group", rule(s("get"), s("*"), s("pods"), nil), pods, true},
		{"other group", rule(s("get"), s("apps"), s("pods"), nil), pods, false},
		{"star resource", rule(s("get"), s(""), s("*"), nil), pods, true},
		{"star resource takes subresources", rule(s("get"), s(""), s("*"), nil), podLog, true},
		{"other resource", rule(s("get"), s(""), s("services"), nil), pods, false},
		{"resource is not its subresource", rule(s("get"), s(""), s("pods"), nil), podLog, false},
		{"subresource", rule(s("get"), s(""), s("pods/log"), nil), podLog, true},
		{"subresource is not the resource", rule(s("get"), s(""), s("pods/log"), nil), pods, false},
		{"star slash subresource", rule(s("update"), s("apps"), s("*/scale"), nil), deploy, true},
		{"star slash other subresource", rule(s("update"), s("apps"), s("*/status"), nil), deploy, false},
		{"star slash on no subresource", rule(s("get"), s(""), s("*/log"), nil), pods, false},
		{"resource slash star is no wildcard", rule(s("get"), s(""), s("pods/*"), nil), podLog, false},
		{"resource name", rule(s("get"), s(""), s("pods"), s("p")), pods, true},
		{"other resource name", rule(s("get"), s(""), s("pods"), s("q")), pods, false},
		{"resource names never match a create", rule(s("create"), s(""), s("configmaps"), s("x")), create, false},
		{"no names: create", rule(s("create"), s(""), s("configmaps"), nil), create, true},
		{"url rule on a resource", urls(s("get"), "/api"), pods, false},
		{"empty rule", rbacv1.PolicyRule{}, pods, false},
	}
	for _, tt := range tests {
		if got := RuleAllows(tt.req, tt.rule); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRuleAllowsNonResource(t *testing.T) {
	get := func(p string) Request { return Request{Verb: "get", Path: p} }
	tests := []struct {
		name string
		rule rbacv1.PolicyRule
		req  Request
		want bool
	}{
		{"exact", urls(s("get"), "/api"), get("/api"), true},
		{"exact is not a prefix", urls(s("get"), "/api"), get("/api/v1"), false},
		{"star", urls(s("get"), "*"), get("/anything"), true},
		{"prefix star", urls(s("get"), "/apis/*"), get("/apis/apps/v1"), true},
		{"prefix star, the bare prefix", urls(s("get"), "/apis/*"), get("/apis/"), true},
		{"prefix star, not the parent", urls(s("get"), "/apis/*"), get("/apis"), false},
		{"other verb", urls(s("post"), "/api"), get("/api"), false},
		{"star verb", urls(s("*"), "/healthz"), get("/healthz"), true},
		{"resource rule on a url", rule(s("*"), s("*"), s("*"), nil), get("/api"), false},
	}
	for _, tt := range tests {
		if got := RuleAllows(tt.req, tt.rule); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestAppliesTo(t *testing.T) {
	alice := Subject{Name: "alice", Groups: s("devs", "system:authenticated")}
	robot := Subject{Name: "system:serviceaccount:ns:robot", Groups: s("system:serviceaccounts")}
	tests := []struct {
		name    string
		who     Subject
		subject rbacv1.Subject
		ns      string
		want    bool
	}{
		{"user", alice, rbacv1.Subject{Kind: rbacv1.UserKind, Name: "alice"}, "", true},
		{"other user", alice, rbacv1.Subject{Kind: rbacv1.UserKind, Name: "bob"}, "", false},
		{"group", alice, rbacv1.Subject{Kind: rbacv1.GroupKind, Name: "devs"}, "", true},
		{"other group", alice, rbacv1.Subject{Kind: rbacv1.GroupKind, Name: "ops"}, "", false},
		{"service account", robot, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "robot", Namespace: "ns"}, "", true},
		{"service account, the binding's namespace", robot, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "robot"}, "ns", true},
		{"service account, no namespace", robot, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "robot"}, "", false},
		{"service account, other namespace", robot, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "robot", Namespace: "other"}, "", false},
		{"unknown kind", alice, rbacv1.Subject{Kind: "Robot", Name: "alice"}, "", false},
	}
	for _, tt := range tests {
		if got := AppliesTo(tt.who, tt.subject, tt.ns); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}
