package apiserver

import (
	"net/http"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func rbacRule(verbs []string, group string, resources []string, names ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{Verbs: verbs, APIGroups: []string{group}, Resources: resources, ResourceNames: names}
}

// grantRole gives who a Role in ns with rules (as the admin), and waits
// until it holds.
func grantRole(t *testing.T, admin http.Handler, ns, name, who string, rules ...rbacv1.PolicyRule) {
	t.Helper()
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/"+ns+"/roles", roleBody(name, rules...)), 201, "")
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/"+ns+"/rolebindings", bindingBody(name, "Role", name, user(who))), 201, "")
}

func TestEscalation(t *testing.T) {
	_, admin, as := rbacServer(t)
	dev := as("dev")
	manage := rbacRule([]string{"create", "update", "get"}, rbacv1.GroupName, []string{"roles", "rolebindings"})
	pods := rbacRule([]string{"get"}, "", []string{"pods"})
	grantRole(t, admin, "default", "manager", "dev", manage, pods)
	roles := rbacPath + "/namespaces/default/roles"
	eventuallyRBAC(t, "dev manages roles", func() bool {
		return do(t, dev, http.MethodPost, roles, roleBody("mine", pods)).Code == 201
	})
	m := expect(t, do(t, dev, http.MethodPost, roles, roleBody("more", rbacRule([]string{"delete"}, "", []string{"pods"}))), 403, metav1.StatusReasonForbidden)
	if !strings.Contains(m["message"].(string), "is attempting to grant RBAC permissions not currently held") {
		t.Fatalf("message: %v", m["message"])
	}
	// an update that grants more is refused too
	mine := expect(t, do(t, dev, http.MethodGet, roles+"/mine", nil), 200, "")
	mine["rules"] = []any{map[string]any{"verbs": []any{"*"}, "apiGroups": []any{""}, "resources": []any{"pods"}}}
	expect(t, do(t, dev, http.MethodPut, roles+"/mine", mine), 403, metav1.StatusReasonForbidden)
	// a binding to a role dev holds all of, yes; to more, no
	bindings := rbacPath + "/namespaces/default/rolebindings"
	expect(t, do(t, dev, http.MethodPost, bindings, bindingBody("b1", "Role", "mine", user("other"))), 201, "")
	expect(t, do(t, dev, http.MethodPost, bindings, bindingBody("b2", "ClusterRole", "cluster-admin", user("other"))), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, dev, http.MethodPost, bindings, bindingBody("b3", "Role", "missing", user("other"))), 403, metav1.StatusReasonForbidden)
	// bind lets dev bind to that one role
	grantRole(t, admin, "default", "binder", "dev", rbacRule([]string{"bind"}, rbacv1.GroupName, []string{"clusterroles"}, "edit"))
	eventuallyRBAC(t, "dev binds edit", func() bool {
		return do(t, dev, http.MethodPost, bindings, bindingBody("b4", "ClusterRole", "edit", user("other"))).Code == 201
	})
	expect(t, do(t, dev, http.MethodPost, bindings, bindingBody("b5", "ClusterRole", "system:aggregate-to-admin", user("other"))), 403, metav1.StatusReasonForbidden)
	// escalate lets dev write roles beyond its own
	grantRole(t, admin, "default", "escalator", "dev", rbacRule([]string{"escalate"}, rbacv1.GroupName, []string{"roles"}))
	eventuallyRBAC(t, "dev escalates", func() bool {
		return do(t, dev, http.MethodPost, roles, roleBody("big", rbacRule([]string{"*"}, "*", []string{"*"}))).Code == 201
	})
	// deletes are never checked
	expect(t, do(t, dev, http.MethodGet, roles+"/big", nil), 200, "")
}

func TestEscalationClusterRoles(t *testing.T) {
	_, admin, as := rbacServer(t)
	ops := as("ops")
	cr := rbacPath + "/clusterroles"
	manage := rbacv1.PolicyRule{Verbs: []string{"create"}, APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles", "clusterrolebindings"}}
	expect(t, do(t, admin, http.MethodPost, cr, roleBody("manager", manage)), 201, "")
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/clusterrolebindings", bindingBody("manager", "ClusterRole", "manager", user("ops"))), 201, "")
	eventuallyRBAC(t, "ops makes a role it holds", func() bool { return do(t, ops, http.MethodPost, cr, roleBody("small", manage)).Code == 201 })
	agg := roleBody("agg")
	agg["aggregationRule"] = map[string]any{"clusterRoleSelectors": []any{map[string]any{"matchLabels": map[string]any{"x": "y"}}}}
	m := expect(t, do(t, ops, http.MethodPost, cr, agg), 403, metav1.StatusReasonForbidden)
	if !strings.Contains(m["message"].(string), "aggregationRule") {
		t.Fatalf("message: %v", m["message"])
	}
	expect(t, do(t, ops, http.MethodPost, rbacPath+"/clusterrolebindings", bindingBody("b", "ClusterRole", "small", user("x"))), 201, "")
	expect(t, do(t, ops, http.MethodPost, rbacPath+"/clusterrolebindings", bindingBody("c", "ClusterRole", "system:aggregate-to-view", user("x"))), 403, metav1.StatusReasonForbidden)
}
