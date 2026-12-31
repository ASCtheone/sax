package apiserver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// tokenAuth knows one bearer token.
type tokenAuth struct{ token string }

func (a tokenAuth) Authenticate(r *http.Request) (User, bool, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case !ok:
		return User{}, false, nil
	case tok != a.token:
		return User{}, false, errors.New("invalid bearer token")
	}
	return User{Name: "system:serviceaccount:default:robot", Groups: []string{"system:serviceaccounts"}}, true, nil
}

func certRequest(method, path, cn string, orgs ...string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: cn, Organization: orgs}}}}}
	return r
}

func TestAuthenticatedUsers(t *testing.T) {
	s, _ := testServer(t)
	s.AddAuthenticator(tokenAuth{token: "good"})
	var got User
	h := s.Authenticated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = UserFrom(r.Context())
		w.WriteHeader(204)
	}))
	serve := func(r *http.Request) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}

	if code := serve(certRequest("GET", "/api", "alice", "devs")); code != 204 || got.Name != "alice" ||
		!slices.Equal(got.Groups, []string{"devs", GroupAuthenticated}) {
		t.Fatalf("certificate: %d %+v", code, got)
	}
	r := httptest.NewRequest("GET", "/api", nil)
	r.Header.Set("Authorization", "Bearer good")
	if code := serve(r); code != 204 || got.Name != "system:serviceaccount:default:robot" ||
		!slices.Contains(got.Groups, GroupAuthenticated) {
		t.Fatalf("token: %d %+v", code, got)
	}
	r = httptest.NewRequest("GET", "/api", nil)
	r.Header.Set("Authorization", "Bearer bad")
	if code := serve(r); code != 401 {
		t.Fatalf("a bad token: %d", code)
	}
	r = httptest.NewRequest("GET", "/version", nil)
	r.Header.Set("Authorization", "Bearer bad")
	if code := serve(r); code != 401 {
		t.Fatalf("a bad token on /version: %d", code)
	}
}

// rules allows what its function says; it records what it was asked.
type rules struct {
	mu    sync.Mutex
	asked []Attributes
	allow func(Attributes) Decision
}

func (a *rules) Authorize(_ context.Context, at Attributes) (Decision, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, at)
	return a.allow(at), "no rule allows it", nil
}

func TestAuthorizer(t *testing.T) {
	s, _ := testServer(t)
	authz := &rules{allow: func(a Attributes) Decision {
		if a.User.Name == "alice" && (a.Verb == "get" || a.Verb == "list" || a.Verb == "watch") {
			return DecisionAllow
		}
		return DecisionNoOpinion
	}}
	s.SetAuthorizer(authz)
	h := s.Authenticated(s.Handler())
	serve := func(r *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	expect(t, serve(certRequest("GET", "/api/v1/namespaces/default/configmaps", "alice")), 200, "")
	if rec := serve(certRequest("GET", "/api/v1/namespaces/default/configmaps?watch=1&timeoutSeconds=1", "alice")); rec.Code != 200 {
		t.Fatalf("watch: %d %s", rec.Code, rec.Body)
	}
	m := expect(t, serve(certRequest("POST", "/api/v1/namespaces/default/configmaps", "alice")), 403, metav1.StatusReasonForbidden)
	if msg := m["message"].(string); !strings.Contains(msg, `User "alice" cannot create resource "configmaps" in API group "" in the namespace "default": no rule allows it`) {
		t.Fatalf("message: %s", msg)
	}
	expect(t, serve(certRequest("GET", "/api/v1/nodes", "bob")), 403, metav1.StatusReasonForbidden)
	// discovery is a non-resource request, asked by its path; health
	// checks are not asked
	expect(t, serve(certRequest("GET", "/api/v1", "alice")), 200, "")
	m = expect(t, serve(certRequest("GET", "/apis", "bob")), 403, metav1.StatusReasonForbidden)
	if msg := m["message"].(string); !strings.Contains(msg, `User "bob" cannot get path "/apis"`) {
		t.Fatalf("message: %s", msg)
	}
	if rec := serve(certRequest("GET", "/healthz", "bob")); rec.Code != 200 {
		t.Fatalf("healthz: %d", rec.Code)
	}

	want := []Attributes{
		{Verb: "list", Resource: "configmaps", Namespace: "default", ResourceRequest: true},
		{Verb: "watch", Resource: "configmaps", Namespace: "default", ResourceRequest: true},
		{Verb: "create", Resource: "configmaps", Namespace: "default", ResourceRequest: true},
		{Verb: "list", Resource: "nodes", ResourceRequest: true},
		{Verb: "get", Path: "/api/v1"},
		{Verb: "get", Path: "/apis"},
	}
	if len(authz.asked) != len(want) {
		t.Fatalf("asked %+v", authz.asked)
	}
	for i, w := range want {
		a := authz.asked[i]
		if a.Verb != w.Verb || a.Resource != w.Resource || a.Namespace != w.Namespace || a.ResourceRequest != w.ResourceRequest ||
			a.Path != w.Path || (w.ResourceRequest && a.APIVersion != "v1") {
			t.Errorf("%d: %+v, want %+v", i, a, w)
		}
	}
}

func TestRequestVerb(t *testing.T) {
	res := &resource{plural: "pods"}
	for _, tc := range []struct {
		method, path string
		t            target
		want         string
	}{
		{"GET", "/x", target{res: res, name: "p"}, "get"},
		{"GET", "/x", target{res: res}, "list"},
		{"GET", "/x?watch=true", target{res: res}, "watch"},
		{"GET", "/x", target{res: res, name: "p", sub: "log"}, "get"},
		{"POST", "/x", target{res: res}, "create"},
		{"PUT", "/x", target{res: res, name: "p"}, "update"},
		{"PATCH", "/x", target{res: res, name: "p"}, "patch"},
		{"DELETE", "/x", target{res: res, name: "p"}, "delete"},
		{"DELETE", "/x", target{res: res}, "deletecollection"},
	} {
		if got := requestVerb(httptest.NewRequest(tc.method, tc.path, nil), tc.t); got != tc.want {
			t.Errorf("%s %s %+v: %s, want %s", tc.method, tc.path, tc.t, got, tc.want)
		}
	}
}

// labeler labels every ConfigMap it is given, and refuses those named
// "refused" and deleting "keep".
type labeler struct {
	mu   sync.Mutex
	seen []AdmissionRequest
}

func (l *labeler) Mutate(_ context.Context, req AdmissionRequest) (runtime.Object, error) {
	l.mu.Lock()
	l.seen = append(l.seen, req)
	l.mu.Unlock()
	cm, ok := req.Object.(*corev1.ConfigMap)
	if !ok {
		return nil, nil
	}
	if cm.Name == "rename" {
		out := cm.DeepCopy()
		out.Name = "other"
		return out, nil
	}
	out := cm.DeepCopy()
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	out.Labels["admitted"] = string(req.Operation)
	return out, nil
}

func (l *labeler) Validate(_ context.Context, req AdmissionRequest) error {
	if req.Name == "refused" {
		return errors.New("refused by policy")
	}
	if req.Operation == OpDelete && req.Name == "keep" {
		return apierrors.NewConflict(req.Resource.GroupResource(), req.Name, errors.New("kept"))
	}
	return nil
}

func TestAdmission(t *testing.T) {
	s, h := testServer(t)
	adm := &labeler{}
	s.AddAdmitter(adm)
	h = AsUser(h, User{Name: "alice", Groups: []string{GroupAuthenticated}})
	const cms = "/api/v1/namespaces/default/configmaps"
	cm := func(name string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name}}
	}

	got := expect(t, do(t, h, "POST", cms, cm("a")), 201, "")
	if dig(got, "metadata", "labels", "admitted") != "CREATE" {
		t.Fatalf("create: %v", got)
	}
	got = expect(t, do(t, h, "PATCH", cms+"/a", `{"data":{"k":"v"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(got, "metadata", "labels", "admitted") != "UPDATE" {
		t.Fatalf("update: %v", got)
	}
	m := expect(t, do(t, h, "POST", cms, cm("refused")), 403, metav1.StatusReasonForbidden)
	if !strings.Contains(m["message"].(string), "admission: refused by policy") {
		t.Fatalf("refusal: %v", m)
	}
	expect(t, do(t, h, "POST", cms, cm("rename")), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, "POST", cms, cm("keep")), 201, "")
	expect(t, do(t, h, "DELETE", cms+"/keep", nil), 409, metav1.StatusReasonConflict)
	expect(t, do(t, h, "DELETE", cms+"/a", nil), 200, "")
	expect(t, do(t, h, "GET", cms+"/a", nil), 404, metav1.StatusReasonNotFound)

	first := adm.seen[0]
	if first.Operation != OpCreate || first.User.Name != "alice" || first.Namespace != "default" || first.Name != "a" ||
		first.Resource.Resource != "configmaps" || first.Kind.Kind != "ConfigMap" || first.OldObject != nil {
		t.Fatalf("the first request: %+v", first)
	}
}
