package apiserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/satoken"
)

// tokenServer is a test server issuing service account tokens, with
// RBAC on; it has a "robot" account in default.
func tokenServer(t *testing.T) (s *Server, admin http.Handler, as func(string, ...string) http.Handler, key *ecdsa.PrivateKey) {
	t.Helper()
	s, admin, as = rbacServer(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableServiceAccountTokens(ServiceAccountTokens{Key: key}); err != nil {
		t.Fatal(err)
	}
	expect(t, do(t, admin, http.MethodPost, "/api/v1/namespaces/default/serviceaccounts", map[string]any{"metadata": map[string]any{"name": "robot"}}), 201, "")
	return s, admin, as, key
}

func tokenRequest(spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest", "spec": spec}
}

const robotToken = "/api/v1/namespaces/default/serviceaccounts/robot/token"

// bearer serves r with the token, through the server's authentication.
func bearer(s *Server, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Authenticated(s.Handler()).ServeHTTP(rec, r)
	return rec
}

func TestTokenRequest(t *testing.T) {
	s, admin, _, key := tokenServer(t)
	m := expect(t, do(t, admin, http.MethodPost, robotToken, tokenRequest(map[string]any{})), 201, "")
	tok, _ := dig(m, "status", "token").(string)
	c, err := satoken.Verify(&key.PublicKey, tok)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "system:serviceaccount:default:robot" || c.Issuer != DefaultIssuer || c.Audience[0] != DefaultIssuer ||
		c.Expiry-c.IssuedAt != 3600 || c.Kubernetes.ServiceAccount.UID == "" {
		t.Fatalf("claims %+v", c)
	}
	if exp := dig(m, "status", "expirationTimestamp"); exp != s.now().Add(time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("expiration %v", exp)
	}
	// the token authenticates as the account, which may do no more than
	// discovery
	who := bearer(s, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", tok)
	if who.Code != 201 || !strings.Contains(who.Body.String(), `"username":"system:serviceaccount:default:robot"`) ||
		!strings.Contains(who.Body.String(), "system:serviceaccounts:default") || !strings.Contains(who.Body.String(), "credential-id") {
		t.Fatalf("whoami: %d %s", who.Code, who.Body)
	}
	if rec := bearer(s, http.MethodGet, "/api/v1/namespaces/default/pods", tok); rec.Code != 403 {
		t.Fatalf("pods: %d", rec.Code)
	}
	// audiences and expiry asked for
	m = expect(t, do(t, admin, http.MethodPost, robotToken, tokenRequest(map[string]any{"audiences": []any{"vault"}, "expirationSeconds": 7200})), 201, "")
	tok2, _ := dig(m, "status", "token").(string)
	if c, _ := satoken.Verify(&key.PublicKey, tok2); c.Audience[0] != "vault" || c.Expiry-c.IssuedAt != 7200 {
		t.Fatalf("claims %+v", c)
	}
	if rec := bearer(s, http.MethodGet, "/api", tok2); rec.Code != 401 {
		t.Fatalf("another audience's token: %d", rec.Code)
	}
	// refused: too short; no such account; not a POST
	expect(t, do(t, admin, http.MethodPost, robotToken, tokenRequest(map[string]any{"expirationSeconds": 60})), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, admin, http.MethodPost, "/api/v1/namespaces/default/serviceaccounts/nobody/token", tokenRequest(map[string]any{})), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, admin, http.MethodGet, robotToken, nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, admin, http.MethodPost, robotToken, "{"), 400, metav1.StatusReasonBadRequest)
	// once the account is gone, so is the token
	expect(t, do(t, admin, http.MethodDelete, "/api/v1/namespaces/default/serviceaccounts/robot", nil), 200, "")
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 401 {
		t.Fatalf("a deleted account's token: %d", rec.Code)
	}
}

func TestTokenExpiry(t *testing.T) {
	s, admin, _, _ := tokenServer(t)
	m := expect(t, do(t, admin, http.MethodPost, robotToken, tokenRequest(map[string]any{"expirationSeconds": 600})), 201, "")
	tok, _ := dig(m, "status", "token").(string)
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 200 {
		t.Fatalf("fresh: %d %s", rec.Code, rec.Body)
	}
	start := s.now()
	s.now = func() time.Time { return start.Add(12 * time.Minute) }
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 401 || !strings.Contains(rec.Body.String(), "expired") {
		t.Fatalf("expired: %d %s", rec.Code, rec.Body)
	}
	// someone else's token (another issuer) is no business of ours
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	foreign, _ := satoken.Sign(other, satoken.Claims{Issuer: "https://example.com"})
	if rec := bearer(s, http.MethodGet, "/api", foreign); rec.Code != 401 || !strings.Contains(rec.Body.String(), "a client certificate is required") {
		t.Fatalf("a foreign token: %d %s", rec.Code, rec.Body)
	}
	// ours, forged
	forged, _ := satoken.Sign(other, satoken.Claims{Issuer: DefaultIssuer})
	if rec := bearer(s, http.MethodGet, "/api", forged); rec.Code != 401 || strings.Contains(rec.Body.String(), "a client certificate is required") {
		t.Fatalf("a forged token: %d %s", rec.Code, rec.Body)
	}
}

func boundPod(t *testing.T, admin http.Handler, name, node, sa string) map[string]any {
	t.Helper()
	p := map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"nodeName": node, "serviceAccountName": sa,
		"containers": []any{map[string]any{"name": "c", "image": "busybox"}}}}
	return expect(t, do(t, admin, http.MethodPost, "/api/v1/namespaces/default/pods", p), 201, "")
}

func TestBoundTokens(t *testing.T) {
	s, admin, as, key := tokenServer(t)
	pod := boundPod(t, admin, "web", "n1", "robot")
	uid := dig(pod, "metadata", "uid")
	bound := tokenRequest(map[string]any{"boundObjectRef": map[string]any{"kind": "Pod", "apiVersion": "v1", "name": "web", "uid": uid}})
	// the pod's node may ask for its token; another node, or for another
	// account, may not
	node := as("system:node:n1", "system:nodes")
	m := expect(t, do(t, node, http.MethodPost, robotToken, bound), 201, "")
	tok, _ := dig(m, "status", "token").(string)
	c, _ := satoken.Verify(&key.PublicKey, tok)
	if c.Kubernetes.Pod == nil || c.Kubernetes.Pod.UID != fmt.Sprint(uid) || c.Kubernetes.Node == nil || c.Kubernetes.Node.Name != "n1" {
		t.Fatalf("claims %+v", c.Kubernetes)
	}
	expect(t, do(t, admin, http.MethodPost, "/api/v1/namespaces/default/serviceaccounts", map[string]any{"metadata": map[string]any{"name": "default"}}), 201, "")
	expect(t, do(t, as("system:node:n2", "system:nodes"), http.MethodPost, robotToken, bound), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, node, http.MethodPost, robotToken, tokenRequest(map[string]any{})), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, node, http.MethodPost, "/api/v1/namespaces/default/serviceaccounts/default/token", bound), 403, metav1.StatusReasonForbidden)
	// a wrong uid, kind or missing pod
	for _, ref := range []map[string]any{
		{"kind": "Pod", "apiVersion": "v1", "name": "web", "uid": "nope"},
		{"kind": "Pod", "apiVersion": "v1", "name": "nope"},
		{"kind": "Deployment", "apiVersion": "apps/v1", "name": "web"},
	} {
		if rec := do(t, admin, http.MethodPost, robotToken, tokenRequest(map[string]any{"boundObjectRef": ref})); rec.Code < 400 {
			t.Errorf("bound to %v: %d", ref, rec.Code)
		}
	}
	// a secret too
	expect(t, do(t, admin, http.MethodPost, "/api/v1/namespaces/default/secrets", map[string]any{"metadata": map[string]any{"name": "s"}}), 201, "")
	expect(t, do(t, admin, http.MethodPost, robotToken, tokenRequest(map[string]any{"boundObjectRef": map[string]any{"kind": "Secret", "apiVersion": "v1", "name": "s"}})), 201, "")
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 200 {
		t.Fatalf("bound token: %d %s", rec.Code, rec.Body)
	}
	who := bearer(s, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", tok)
	if !strings.Contains(who.Body.String(), `"authentication.kubernetes.io/pod-name":["web"]`) {
		t.Fatalf("extra: %s", who.Body)
	}
	// once the pod is gone, its token is no good
	expect(t, do(t, admin, http.MethodDelete, "/api/v1/namespaces/default/pods/web?gracePeriodSeconds=0", nil), 200, "")
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 401 {
		t.Fatalf("a deleted pod's token: %d", rec.Code)
	}
}

func TestTokenDiscovery(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodGet, "/api/v1", nil), 200, "")
	for _, r := range m["resources"].([]any) {
		if r.(map[string]any)["name"] == "serviceaccounts/token" {
			if r.(map[string]any)["kind"] != "TokenRequest" || r.(map[string]any)["group"] != "authentication.k8s.io" {
				t.Fatalf("%v", r)
			}
			return
		}
	}
	t.Fatal("no serviceaccounts/token")
}

func TestTokensNeedAKey(t *testing.T) {
	s, h := testServer(t)
	if err := s.EnableServiceAccountTokens(ServiceAccountTokens{}); err == nil {
		t.Fatal("no key: no error")
	}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/serviceaccounts", map[string]any{"metadata": map[string]any{"name": "robot"}}), 201, "")
	expect(t, do(t, h, http.MethodPost, robotToken, tokenRequest(map[string]any{})), 503, metav1.StatusReasonServiceUnavailable)
}
