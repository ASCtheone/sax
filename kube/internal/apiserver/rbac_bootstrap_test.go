package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/asc/sax/kube/internal/rbac"
)

func TestReconcileBootstrapPolicy(t *testing.T) {
	s, h := testServer(t)
	if err := s.reconcileBootstrapPolicy(); err != nil {
		t.Fatal(err)
	}
	for _, r := range rbac.ClusterRoles() {
		expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterroles/"+r.Name, nil), 200, "")
	}
	for _, b := range rbac.ClusterRoleBindings() {
		expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterrolebindings/"+b.Name, nil), 200, "")
	}
	// a change to a bootstrap role or binding is put back, kept
	// additions aside; one marked autoupdate=false is left alone
	disc := expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterroles/system:discovery", nil), 200, "")
	disc["rules"] = []any{map[string]any{"verbs": []any{"get"}, "nonResourceURLs": []any{"/extra"}}}
	expect(t, do(t, h, http.MethodPut, rbacPath+"/clusterroles/system:discovery", disc), 200, "")
	bind := expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterrolebindings/cluster-admin", nil), 200, "")
	bind["subjects"] = []any{map[string]any{"kind": "User", "name": "root"}}
	expect(t, do(t, h, http.MethodPut, rbacPath+"/clusterrolebindings/cluster-admin", bind), 200, "")
	view := expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterroles/system:aggregate-to-view", nil), 200, "")
	view["metadata"].(map[string]any)["annotations"] = map[string]any{rbacv1.AutoUpdateAnnotationKey: "false"}
	view["rules"] = []any{}
	expect(t, do(t, h, http.MethodPut, rbacPath+"/clusterroles/system:aggregate-to-view", view), 200, "")
	expect(t, do(t, h, http.MethodDelete, rbacPath+"/clusterrolebindings/system:node", nil), 200, "")

	if err := s.reconcileBootstrapPolicy(); err != nil {
		t.Fatal(err)
	}
	disc = expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterroles/system:discovery", nil), 200, "")
	// reconciliation adds the missing rules one URL each
	if r := disc["rules"].([]any); len(r) < 2 || !strings.Contains(fmt.Sprint(r), "/extra") || !strings.Contains(fmt.Sprint(r), "/apis/*") {
		t.Errorf("system:discovery: %v, want the bootstrap rules and the extra one", r)
	}
	bind = expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterrolebindings/cluster-admin", nil), 200, "")
	if n := len(bind["subjects"].([]any)); n != 2 {
		t.Errorf("cluster-admin's binding: %v", bind["subjects"])
	}
	view = expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterroles/system:aggregate-to-view", nil), 200, "")
	if rules, _ := view["rules"].([]any); len(rules) != 0 {
		t.Errorf("a protected role was changed: %v", view["rules"])
	}
	expect(t, do(t, h, http.MethodGet, rbacPath+"/clusterrolebindings/system:node", nil), 200, "")
}
