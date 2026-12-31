package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const authzPath = "/apis/authorization.k8s.io/v1"

func canI(attrs map[string]any) map[string]any {
	return map[string]any{"spec": map[string]any{"resourceAttributes": attrs}}
}

func TestSelfSubjectAccessReview(t *testing.T) {
	_, admin, as := rbacServer(t)
	alice := as("alice")
	grantRole(t, admin, "default", "reader", "alice", rbacRule([]string{"get"}, "", []string{"pods", "pods/log"}))
	ssar := authzPath + "/selfsubjectaccessreviews"
	eventuallyRBAC(t, "alice may get pods", func() bool {
		rec := do(t, alice, http.MethodPost, ssar, canI(map[string]any{"verb": "get", "resource": "pods", "namespace": "default"}))
		return rec.Code == 201 && dig(decode(t, rec), "status", "allowed") == true
	})
	m := expect(t, do(t, alice, http.MethodPost, ssar, canI(map[string]any{"verb": "get", "resource": "pods", "subresource": "log", "namespace": "default"})), 201, "")
	if dig(m, "status", "allowed") != true || !strings.Contains(fmt.Sprint(dig(m, "status", "reason")), `RoleBinding "default/reader"`) {
		t.Fatalf("pods/log: %v", m["status"])
	}
	m = expect(t, do(t, alice, http.MethodPost, ssar, canI(map[string]any{"verb": "delete", "resource": "pods", "namespace": "default"})), 201, "")
	if dig(m, "status", "allowed") == true {
		t.Fatalf("delete: %v", m["status"])
	}
	m = expect(t, do(t, alice, http.MethodPost, ssar, map[string]any{"spec": map[string]any{"nonResourceAttributes": map[string]any{"verb": "get", "path": "/apis"}}}), 201, "")
	if dig(m, "status", "allowed") != true {
		t.Fatalf("/apis: %v", m["status"])
	}
	expect(t, do(t, alice, http.MethodPost, ssar, map[string]any{"spec": map[string]any{}}), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, admin, http.MethodGet, ssar, nil), 405, metav1.StatusReasonMethodNotAllowed)
	// alice may not ask about others
	expect(t, do(t, alice, http.MethodPost, authzPath+"/subjectaccessreviews", nil), 403, metav1.StatusReasonForbidden)
}

func TestSubjectAccessReview(t *testing.T) {
	_, admin, _ := rbacServer(t)
	sar := func(spec map[string]any) map[string]any {
		return expect(t, do(t, admin, http.MethodPost, authzPath+"/subjectaccessreviews", map[string]any{"spec": spec}), 201, "")
	}
	m := sar(map[string]any{"user": "system:node:n1", "groups": []any{"system:nodes"},
		"resourceAttributes": map[string]any{"verb": "update", "resource": "pods", "subresource": "status", "namespace": "x"}})
	if dig(m, "status", "allowed") != true {
		t.Fatalf("node: %v", m["status"])
	}
	m = sar(map[string]any{"user": "nobody", "resourceAttributes": map[string]any{"verb": "get", "resource": "secrets"}})
	if dig(m, "status", "allowed") == true {
		t.Fatalf("nobody: %v", m["status"])
	}
	expect(t, do(t, admin, http.MethodPost, authzPath+"/subjectaccessreviews",
		map[string]any{"spec": map[string]any{"resourceAttributes": map[string]any{"verb": "get"}}}), 422, metav1.StatusReasonInvalid)
	// a local review must ask about its own namespace
	local := authzPath + "/namespaces/default/localsubjectaccessreviews"
	m = expect(t, do(t, admin, http.MethodPost, local, map[string]any{"spec": map[string]any{"user": "system:node:n1", "groups": []any{"system:nodes"},
		"resourceAttributes": map[string]any{"verb": "get", "resource": "services", "namespace": "default"}}}), 201, "")
	if dig(m, "status", "allowed") != true {
		t.Fatalf("local: %v", m["status"])
	}
	expect(t, do(t, admin, http.MethodPost, local, map[string]any{"spec": map[string]any{"user": "u",
		"resourceAttributes": map[string]any{"verb": "get", "resource": "configmaps", "namespace": "other"}}}), 422, metav1.StatusReasonInvalid)
}

func TestSelfSubjectRulesReview(t *testing.T) {
	_, admin, as := rbacServer(t)
	grantRole(t, admin, "default", "reader", "alice", rbacRule([]string{"list"}, "apps", []string{"deployments"}))
	alice := as("alice")
	path := authzPath + "/selfsubjectrulesreviews"
	eventuallyRBAC(t, "alice's rules list deployments", func() bool {
		m := expect(t, do(t, alice, http.MethodPost, path, map[string]any{"spec": map[string]any{"namespace": "default"}}), 201, "")
		return strings.Contains(fmt.Sprint(dig(m, "status", "resourceRules")), "deployments") &&
			strings.Contains(fmt.Sprint(dig(m, "status", "nonResourceRules")), "/apis/*")
	})
	m := expect(t, do(t, as("root", GroupMasters), http.MethodPost, path, map[string]any{"spec": map[string]any{"namespace": "default"}}), 201, "")
	if !strings.Contains(fmt.Sprint(dig(m, "status", "resourceRules")), "[*]") {
		t.Fatalf("a superuser: %v", m["status"])
	}
	expect(t, do(t, alice, http.MethodPost, path, map[string]any{"spec": map[string]any{}}), 422, metav1.StatusReasonInvalid)
}

func TestSelfSubjectReview(t *testing.T) {
	_, _, as := rbacServer(t)
	m := expect(t, do(t, as("alice", "devs"), http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", map[string]any{}), 201, "")
	if dig(m, "status", "userInfo", "username") != "alice" || !strings.Contains(fmt.Sprint(dig(m, "status", "userInfo", "groups")), "devs") {
		t.Fatalf("%v", m)
	}
}

// Without RBAC (no authorizer), every review is allowed.
func TestAccessReviewWithoutAuthorizer(t *testing.T) {
	_, h := testServer(t)
	h = AsUser(h, User{Name: "x"})
	m := expect(t, do(t, h, http.MethodPost, authzPath+"/selfsubjectaccessreviews", canI(map[string]any{"verb": "get", "resource": "pods"})), 201, "")
	if dig(m, "status", "allowed") != true {
		t.Fatalf("%v", m["status"])
	}
	m = expect(t, do(t, h, http.MethodPost, authzPath+"/selfsubjectrulesreviews", map[string]any{"spec": map[string]any{"namespace": "default"}}), 201, "")
	if dig(m, "status", "incomplete") != true {
		t.Fatalf("%v", m["status"])
	}
	// a review has no table: 406
	review := map[string]any{"spec": map[string]any{"nonResourceAttributes": map[string]any{"path": "/", "verb": "get"}}}
	rec := do(t, h, http.MethodPost, authzPath+"/selfsubjectaccessreviews", review, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if rec.Code != http.StatusNotAcceptable {
		t.Fatalf("table of a review: %d %s", rec.Code, rec.Body)
	}
}
