package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const whoami = "/apis/authentication.k8s.io/v1/selfsubjectreviews"

func TestImpersonation(t *testing.T) {
	_, admin, as := rbacServer(t)
	m := expect(t, do(t, admin, http.MethodPost, whoami, map[string]any{}, "Impersonate-User", "alice", "Impersonate-Group", "devs"), 201, "")
	info := fmt.Sprint(dig(m, "status", "userInfo"))
	if dig(m, "status", "userInfo", "username") != "alice" || !strings.Contains(info, "devs") || !strings.Contains(info, GroupAuthenticated) ||
		strings.Contains(info, GroupMasters) {
		t.Fatalf("as alice: %v", info)
	}
	// a service account is in its groups
	m = expect(t, do(t, admin, http.MethodPost, whoami, map[string]any{}, "Impersonate-User", "system:serviceaccount:ns:robot",
		"Impersonate-Extra-Scopes", "a"), 201, "")
	if info := fmt.Sprint(dig(m, "status", "userInfo")); !strings.Contains(info, "system:serviceaccounts:ns") || !strings.Contains(info, "scopes:[a]") {
		t.Fatalf("as a service account: %v", info)
	}
	// as alice, nothing beyond discovery
	expect(t, do(t, admin, http.MethodGet, "/api/v1/secrets", nil, "Impersonate-User", "alice"), 403, metav1.StatusReasonForbidden)
	// groups need a user
	expect(t, do(t, admin, http.MethodGet, "/api", nil, "Impersonate-Group", "devs"), 400, metav1.StatusReasonBadRequest)
	// impersonating needs the impersonate verb on the user and each group
	bob := as("bob")
	expect(t, do(t, bob, http.MethodGet, "/api", nil, "Impersonate-User", "alice"), 403, metav1.StatusReasonForbidden)
	imp := rbacv1.PolicyRule{Verbs: []string{"impersonate"}, APIGroups: []string{""}, Resources: []string{"users"}, ResourceNames: []string{"alice"}}
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/clusterroles", roleBody("imp", imp)), 201, "")
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/clusterrolebindings", bindingBody("imp", "ClusterRole", "imp", user("bob"))), 201, "")
	eventuallyRBAC(t, "bob impersonates alice", func() bool {
		return do(t, bob, http.MethodGet, "/api", nil, "Impersonate-User", "alice").Code == 200
	})
	expect(t, do(t, bob, http.MethodGet, "/api", nil, "Impersonate-User", "alice", "Impersonate-Group", GroupMasters), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, bob, http.MethodGet, "/api", nil, "Impersonate-User", "carol"), 403, metav1.StatusReasonForbidden)
}
