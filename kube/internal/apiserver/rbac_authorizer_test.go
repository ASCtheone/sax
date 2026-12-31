package apiserver

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// rbacServer is a test server with RBAC on; admin is its handler as the
// superuser, as returns it as another user.
func rbacServer(t *testing.T) (s *Server, admin http.Handler, as func(name string, groups ...string) http.Handler) {
	t.Helper()
	s, h := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.EnableRBAC(ctx, t.Logf); err != nil {
		t.Fatal(err)
	}
	as = func(name string, groups ...string) http.Handler {
		return AsUser(h, User{Name: name, Groups: append(groups, GroupAuthenticated)})
	}
	return s, AsUser(h, InternalUser), as
}

// eventually retries check until it holds (the cache follows the store's
// watch).
func eventuallyRBAC(t *testing.T, what string, check func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func roleBody(name string, rules ...rbacv1.PolicyRule) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name}, "rules": rules}
}

func bindingBody(name, kind, role string, subjects ...rbacv1.Subject) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name},
		"roleRef": map[string]any{"apiGroup": rbacv1.GroupName, "kind": kind, "name": role}, "subjects": subjects}
}

func user(name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: name}
}

func TestRBACAuthorizer(t *testing.T) {
	_, admin, as := rbacServer(t)
	alice := as("alice")
	cms := "/api/v1/namespaces/default/configmaps"
	// nothing yet but discovery
	expect(t, do(t, alice, http.MethodGet, cms, nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, alice, http.MethodGet, "/apis", nil), 200, "")
	expect(t, do(t, alice, http.MethodGet, "/sax/v1/backup", nil), 403, metav1.StatusReasonForbidden)
	// a Role in default, bound to alice
	read := rbacv1.PolicyRule{Verbs: []string{"get", "list"}, APIGroups: []string{""}, Resources: []string{"configmaps"}}
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/default/roles", roleBody("reader", read)), 201, "")
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/default/rolebindings", bindingBody("read", "Role", "reader", user("alice"))), 201, "")
	eventuallyRBAC(t, "alice lists configmaps", func() bool { return do(t, alice, http.MethodGet, cms, nil).Code == 200 })
	expect(t, do(t, alice, http.MethodPost, cms, map[string]any{"metadata": map[string]any{"name": "x"}}), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, alice, http.MethodGet, "/api/v1/namespaces/kube-system/configmaps", nil), 403, metav1.StatusReasonForbidden)
	// a ClusterRole bound in a namespace, to a group
	pods := rbacv1.PolicyRule{Verbs: []string{"*"}, APIGroups: []string{""}, Resources: []string{"pods", "pods/log"}}
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/clusterroles", roleBody("pods", pods)), 201, "")
	devs := rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "devs"}
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/kube-system/rolebindings", bindingBody("pods", "ClusterRole", "pods", devs)), 201, "")
	bob := as("bob", "devs")
	eventuallyRBAC(t, "devs list kube-system's pods", func() bool {
		return do(t, bob, http.MethodGet, "/api/v1/namespaces/kube-system/pods", nil).Code == 200
	})
	expect(t, do(t, bob, http.MethodGet, "/api/v1/namespaces/default/pods", nil), 403, metav1.StatusReasonForbidden)
	// deleting the binding takes it back
	expect(t, do(t, admin, http.MethodDelete, rbacPath+"/namespaces/default/rolebindings/read", nil), 200, "")
	eventuallyRBAC(t, "alice loses configmaps", func() bool { return do(t, alice, http.MethodGet, cms, nil).Code == 403 })
	// a ClusterRoleBinding to a service account
	robot := rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "robot", Namespace: "default"}
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/clusterrolebindings", bindingBody("robot", "ClusterRole", "pods", robot)), 201, "")
	sa := as("system:serviceaccount:default:robot", "system:serviceaccounts")
	eventuallyRBAC(t, "the robot lists every pod", func() bool { return do(t, sa, http.MethodGet, "/api/v1/pods", nil).Code == 200 })
}

func TestRBACAuthorizerBootstrap(t *testing.T) {
	_, _, as := rbacServer(t)
	node := as("system:node:n1", "system:nodes")
	expect(t, do(t, node, http.MethodGet, "/api/v1/pods?fieldSelector=spec.nodeName%3Dn1", nil), 200, "")
	expect(t, do(t, node, http.MethodGet, "/api/v1/secrets", nil), 403, metav1.StatusReasonForbidden) // the Node authorizer
	expect(t, do(t, node, http.MethodPost, "/api/v1/namespaces/default/pods", map[string]any{"metadata": map[string]any{"name": "x"}}), 403, metav1.StatusReasonForbidden)
	masters := as("someone", GroupMasters)
	expect(t, do(t, masters, http.MethodPost, rbacPath+"/clusterroles", roleBody("any")), 201, "")
	// the masters keep their access without the cluster-admin binding
	expect(t, do(t, masters, http.MethodDelete, rbacPath+"/clusterrolebindings/cluster-admin", nil), 200, "")
	expect(t, do(t, masters, http.MethodGet, "/sax/v1/nothing", nil), 404, metav1.StatusReasonNotFound)
}

func TestRBACAuthorizerReasons(t *testing.T) {
	s, _, _ := rbacServer(t)
	d, reason, err := s.authorizer.Authorize(context.Background(), Attributes{
		User: User{Name: "n", Groups: []string{"system:nodes"}}, Verb: "get", Resource: "pods", Namespace: "x", ResourceRequest: true})
	if d != DecisionAllow || err != nil || !strings.Contains(reason, `ClusterRoleBinding "system:node" of ClusterRole "system:node" to Group "system:nodes"`) {
		t.Fatalf("%v %q %v", d, reason, err)
	}
	if d, _, _ := s.authorizer.Authorize(context.Background(), Attributes{User: User{Name: "n"}, Verb: "get", Resource: "pods", ResourceRequest: true}); d != DecisionNoOpinion {
		t.Fatalf("nobody: %v", d)
	}
}

// A rule with resourceNames allows a list or watch that selects one of
// them by metadata.name (cert-manager's webhook watches its CA's Secret
// so).
func TestRBACAuthorizerListByName(t *testing.T) {
	_, admin, as := rbacServer(t)
	rule := rbacv1.PolicyRule{Verbs: []string{"get", "list", "watch"}, APIGroups: []string{""},
		Resources: []string{"secrets"}, ResourceNames: []string{"ca"}}
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/default/roles", roleBody("ca", rule)), 201, "")
	expect(t, do(t, admin, http.MethodPost, rbacPath+"/namespaces/default/rolebindings", bindingBody("ca", "Role", "ca", user("hook"))), 201, "")
	hook := as("hook")
	secrets := "/api/v1/namespaces/default/secrets"
	eventuallyRBAC(t, "hook gets its secret", func() bool { return do(t, hook, http.MethodGet, secrets+"/ca", nil).Code != 403 })
	// (with more terms, as Kubernetes: they only narrow it)
	for _, q := range []string{"?fieldSelector=metadata.name%3Dca", "?fieldSelector=metadata.name%3D%3Dca", "?fieldSelector=metadata.name%3Dca,type%3Dx"} {
		expect(t, do(t, hook, http.MethodGet, secrets+q, nil), 200, "")
	}
	for _, q := range []string{"", "?fieldSelector=metadata.name%3Dother", "?fieldSelector=metadata.name!%3Dca",
		"?fieldSelector=metadata.name%3D..", "?fieldSelector=%3D%3D%3D"} {
		expect(t, do(t, hook, http.MethodGet, secrets+q, nil), 403, metav1.StatusReasonForbidden)
	}
}

func TestSelectedName(t *testing.T) {
	for q, want := range map[string]string{
		"": "", "fieldSelector=metadata.name%3Dca": "ca", "fieldSelector=metadata.name%3D%3Dca": "ca",
		"fieldSelector=metadata.name!%3Dca": "", "fieldSelector=metadata.name%3Da%2Fb": "",
		"fieldSelector=metadata.name%3Dca,type%3Dx": "ca", "fieldSelector=%3D%3D%3D": "",
	} {
		r, _ := http.NewRequest(http.MethodGet, "/api/v1/secrets?"+q, nil)
		if got := selectedName(r); got != want {
			t.Errorf("%q: %q, want %q", q, got, want)
		}
	}
}
