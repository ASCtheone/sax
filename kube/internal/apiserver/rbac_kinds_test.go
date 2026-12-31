package apiserver

import (
	"net/http"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const rbacPath = "/apis/rbac.authorization.k8s.io/v1"

func TestRBACKinds(t *testing.T) {
	_, h := testServer(t)
	role := map[string]any{"metadata": map[string]any{"name": "reader"},
		"rules": []any{map[string]any{"verbs": []any{"get"}, "apiGroups": []any{""}, "resources": []any{"pods"}}}}
	expect(t, do(t, h, http.MethodPost, rbacPath+"/namespaces/default/roles", role), 201, "")
	rb := map[string]any{"metadata": map[string]any{"name": "read"},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "reader"},
		"subjects": []any{map[string]any{"kind": "User", "name": "alice"}, map[string]any{"kind": "ServiceAccount", "name": "robot"}}}
	got := expect(t, do(t, h, http.MethodPost, rbacPath+"/namespaces/default/rolebindings", rb), 201, "")
	if subj := got["subjects"].([]any); dig(subj[0].(map[string]any), "apiGroup") != "rbac.authorization.k8s.io" || dig(subj[1].(map[string]any), "apiGroup") != nil {
		t.Fatalf("subjects' API groups aren't defaulted: %v", subj)
	}
	// roleRef is fixed
	got["roleRef"] = map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "view"}
	expect(t, do(t, h, http.MethodPut, rbacPath+"/namespaces/default/rolebindings/read", got), 422, metav1.StatusReasonInvalid)

	cr := map[string]any{"metadata": map[string]any{"name": "urls"},
		"rules": []any{map[string]any{"verbs": []any{"get"}, "nonResourceURLs": []any{"/healthz"}}}}
	expect(t, do(t, h, http.MethodPost, rbacPath+"/clusterroles", cr), 201, "")
	crb := map[string]any{"metadata": map[string]any{"name": "urls"},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "urls"},
		"subjects": []any{map[string]any{"kind": "Group", "name": "devs"}}}
	expect(t, do(t, h, http.MethodPost, rbacPath+"/clusterrolebindings", crb), 201, "")
	tbl := do(t, h, http.MethodGet, rbacPath+"/clusterrolebindings", nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(tbl.Body.String(), "ClusterRole/urls") {
		t.Fatalf("table: %s", tbl.Body)
	}
	if tbl := do(t, h, http.MethodGet, rbacPath+"/namespaces/default/roles", nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io"); !strings.Contains(tbl.Body.String(), "2026-12-29T12:00:00Z") {
		t.Fatalf("roles' table: %s", tbl.Body)
	}
}

func TestRBACValidation(t *testing.T) {
	_, h := testServer(t)
	for name, tc := range map[string]struct {
		path string
		body map[string]any
	}{
		"no verbs": {rbacPath + "/clusterroles", map[string]any{"metadata": map[string]any{"name": "a"},
			"rules": []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}}}},
		"no resources": {rbacPath + "/clusterroles", map[string]any{"metadata": map[string]any{"name": "a"},
			"rules": []any{map[string]any{"verbs": []any{"get"}, "apiGroups": []any{""}}}}},
		"no groups": {rbacPath + "/clusterroles", map[string]any{"metadata": map[string]any{"name": "a"},
			"rules": []any{map[string]any{"verbs": []any{"get"}, "resources": []any{"pods"}}}}},
		"urls and resources": {rbacPath + "/clusterroles", map[string]any{"metadata": map[string]any{"name": "a"},
			"rules": []any{map[string]any{"verbs": []any{"get"}, "resources": []any{"pods"}, "nonResourceURLs": []any{"/x"}}}}},
		"urls in a role": {rbacPath + "/namespaces/default/roles", map[string]any{"metadata": map[string]any{"name": "a"},
			"rules": []any{map[string]any{"verbs": []any{"get"}, "nonResourceURLs": []any{"/x"}}}}},
		"a cluster binding to a role": {rbacPath + "/clusterrolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "x"}}},
		"a binding to another group": {rbacPath + "/namespaces/default/rolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef": map[string]any{"apiGroup": "example.com", "kind": "Role", "name": "x"}}},
		"a binding to no name": {rbacPath + "/namespaces/default/rolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role"}}},
		"a subject of no kind": {rbacPath + "/namespaces/default/rolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "x"},
			"subjects": []any{map[string]any{"kind": "Robot", "name": "r"}}}},
		"a subject of no name": {rbacPath + "/namespaces/default/rolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "x"},
			"subjects": []any{map[string]any{"kind": "User"}}}},
		"a service account of no namespace": {rbacPath + "/clusterrolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "x"},
			"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "r"}}}},
		"a service account in a group": {rbacPath + "/namespaces/default/rolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "x"},
			"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "r", "apiGroup": "example.com"}}}},
		"a user in another group": {rbacPath + "/namespaces/default/rolebindings", map[string]any{"metadata": map[string]any{"name": "a"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "x"},
			"subjects": []any{map[string]any{"kind": "User", "name": "r", "apiGroup": "example.com"}}}},
	} {
		if rec := do(t, h, http.MethodPost, tc.path, tc.body); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestBindingRoleRefAPIGroupDefaulted(t *testing.T) {
	rb := &rbacv1.RoleBinding{RoleRef: rbacv1.RoleRef{Kind: "Role", Name: "reader"},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, Name: "u"}, {Kind: rbacv1.ServiceAccountKind, Name: "sa", Namespace: "default"}}}
	roleBindings().prepare(rb, nil)
	if rb.RoleRef.APIGroup != rbacv1.GroupName || rb.Subjects[0].APIGroup != rbacv1.GroupName || rb.Subjects[1].APIGroup != "" {
		t.Fatalf("defaults: %+v", rb)
	}
	crb := &rbacv1.ClusterRoleBinding{RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "view"}}
	clusterRoleBindings().prepare(crb, nil)
	if crb.RoleRef.APIGroup != rbacv1.GroupName {
		t.Fatalf("cluster binding: %+v", crb.RoleRef)
	}
	if errs := roleBindings().validate(rb, nil); len(errs) > 0 {
		t.Fatalf("defaulted binding refused: %v", errs)
	}
}
