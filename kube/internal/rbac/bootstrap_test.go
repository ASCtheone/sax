package rbac

import (
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// allows is whether one of the rules allows req.
func allows(rules []rbacv1.PolicyRule, req Request) bool {
	for _, r := range rules {
		if RuleAllows(req, r) {
			return true
		}
	}
	return false
}

func role(t *testing.T, name string) rbacv1.ClusterRole {
	t.Helper()
	for _, r := range ClusterRoles() {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no bootstrap role %s", name)
	return rbacv1.ClusterRole{}
}

func res(verb, group, resource, sub, ns string) Request {
	return Request{ResourceRequest: true, Verb: verb, APIGroup: group, Resource: resource, Subresource: sub, Namespace: ns}
}

func TestBootstrapRoles(t *testing.T) {
	for _, r := range ClusterRoles() {
		if r.Annotations[rbacv1.AutoUpdateAnnotationKey] != "true" || r.Labels[BootstrappingLabel] != "rbac-defaults" {
			t.Errorf("%s: not marked a bootstrap role: %v %v", r.Name, r.Labels, r.Annotations)
		}
	}
	admin := role(t, "cluster-admin")
	if !allows(admin.Rules, res("delete", "anything", "everything", "", "")) || !allows(admin.Rules, Request{Verb: "get", Path: "/metrics"}) {
		t.Error("cluster-admin is not everything")
	}
	disc := role(t, "system:discovery")
	for _, p := range []string{"/api", "/api/v1", "/apis", "/apis/apps/v1", "/openapi/v3", "/version", "/healthz"} {
		if !allows(disc.Rules, Request{Verb: "get", Path: p}) {
			t.Errorf("system:discovery: %s", p)
		}
	}
	if allows(disc.Rules, Request{Verb: "get", Path: "/sax/v1/backup"}) {
		t.Error("system:discovery reaches the backup")
	}
	for name, label := range map[string]string{"admin": "aggregate-to-admin", "edit": "aggregate-to-edit", "view": "aggregate-to-view"} {
		r := role(t, name)
		if r.AggregationRule == nil || r.AggregationRule.ClusterRoleSelectors[0].MatchLabels[AggregateLabelPrefix+label] != "true" {
			t.Errorf("%s: aggregation %v", name, r.AggregationRule)
		}
	}
	if role(t, "edit").Labels[AggregateLabelPrefix+"aggregate-to-admin"] != "true" || role(t, "view").Labels[AggregateLabelPrefix+"aggregate-to-edit"] != "true" {
		t.Error("edit and view don't aggregate up")
	}
	view := role(t, "system:aggregate-to-view")
	if !allows(view.Rules, res("list", "apps", "deployments", "", "ns")) || allows(view.Rules, res("get", "", "secrets", "", "ns")) {
		t.Error("view: deployments yes, secrets no")
	}
	edit := role(t, "system:aggregate-to-edit")
	if !allows(edit.Rules, res("create", "", "serviceaccounts", "token", "ns")) || !allows(edit.Rules, res("create", "", "pods", "exec", "ns")) {
		t.Error("edit: tokens and exec")
	}
	if !allows(role(t, "system:aggregate-to-admin").Rules, res("create", rbacv1.GroupName, "rolebindings", "", "ns")) {
		t.Error("admin: rolebindings")
	}
	basic := role(t, "system:basic-user")
	if !allows(basic.Rules, res("create", "authorization.k8s.io", "selfsubjectaccessreviews", "", "")) {
		t.Error("basic-user: can-i")
	}
}

// The node role covers what the node agent does (kube/internal/agent).
func TestNodeRole(t *testing.T) {
	node := role(t, NodeRole)
	for _, r := range []Request{
		res("watch", "", "pods", "", ""), res("delete", "", "pods", "", "ns"), res("update", "", "pods", "status", "ns"),
		res("create", "", "nodes", "", ""), res("patch", "", "nodes", "", ""), res("update", "", "nodes", "status", ""),
		res("list", "", "services", "", ""), res("watch", "", "namespaces", "", ""),
		res("watch", "discovery.k8s.io", "endpointslices", "", ""), res("list", "", "persistentvolumes", "", ""),
		res("get", "node.k8s.io", "runtimeclasses", "", ""), res("watch", "networking.k8s.io", "networkpolicies", "", ""),
		res("watch", "networking.k8s.io", "ingresses", "", ""), res("watch", "networking.k8s.io", "ingressclasses", "", ""),
		res("create", "", "events", "", "ns"), res("patch", "", "events", "", "kube-system"),
		res("create", "events.k8s.io", "events", "", "ns"), res("patch", "events.k8s.io", "events", "", "default"),
	} {
		if !allows(node.Rules, r) {
			t.Errorf("the node role can't %+v", r)
		}
	}
	// what nodes do only for their own pods is the Node authorizer's
	for _, r := range []Request{res("create", "", "pods", "", "ns"), res("delete", "", "secrets", "", "ns"),
		res("watch", "", "secrets", "", ""), res("get", "", "configmaps", "", "ns"), res("get", "", "persistentvolumeclaims", "", "ns"),
		res("create", "", "serviceaccounts", "token", "ns"), res("update", "coordination.k8s.io", "leases", "", "kube-node-lease"),
		res("delete", "", "persistentvolumes", "", ""), res("create", rbacv1.GroupName, "clusterrolebindings", "", "")} {
		if allows(node.Rules, r) {
			t.Errorf("the node role can %+v", r)
		}
	}
	var bound bool
	for _, b := range ClusterRoleBindings() {
		if b.RoleRef.Name == NodeRole && b.Subjects[0].Name == NodesGroup {
			bound = true
		}
	}
	if !bound {
		t.Error("system:nodes isn't bound to the node role")
	}
}

func TestBootstrapBindings(t *testing.T) {
	want := map[string]string{"cluster-admin": "system:masters", "system:discovery": "system:authenticated",
		"system:basic-user": "system:authenticated", "system:public-info-viewer": "system:unauthenticated",
		IssuerDiscoveryRole: ServiceAccountsGroup}
	roles := map[string]bool{}
	for _, r := range ClusterRoles() {
		roles[r.Name] = true
	}
	got := map[string][]string{}
	for _, b := range ClusterRoleBindings() {
		if !roles[b.RoleRef.Name] || b.RoleRef.Kind != "ClusterRole" || b.RoleRef.APIGroup != rbacv1.GroupName {
			t.Errorf("%s: binds %+v", b.Name, b.RoleRef)
		}
		for _, s := range b.Subjects {
			got[b.RoleRef.Name] = append(got[b.RoleRef.Name], s.Name)
		}
	}
	for role, group := range want {
		found := false
		for _, g := range got[role] {
			found = found || g == group
		}
		if !found {
			t.Errorf("%s: subjects %v, want %s among them", role, got[role], group)
		}
	}
}
