package apiserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/satoken"
)

const tokenReviews = "/apis/authentication.k8s.io/v1/tokenreviews"

func reviewToken(t *testing.T, h http.Handler, token string, audiences ...string) map[string]any {
	t.Helper()
	spec := map[string]any{"token": token}
	if len(audiences) > 0 {
		spec["audiences"] = audiences
	}
	m := expect(t, do(t, h, http.MethodPost, tokenReviews, map[string]any{"apiVersion": "authentication.k8s.io/v1",
		"kind": "TokenReview", "spec": spec}), 201, "")
	st, _ := m["status"].(map[string]any)
	return st
}

func issue(t *testing.T, admin http.Handler, spec map[string]any) string {
	t.Helper()
	m := expect(t, do(t, admin, http.MethodPost, robotToken, tokenRequest(spec)), 201, "")
	tok, _ := dig(m, "status", "token").(string)
	return tok
}

func TestTokenReview(t *testing.T) {
	s, admin, as, _ := tokenServer(t)
	tok := issue(t, admin, map[string]any{})
	st := reviewToken(t, admin, tok)
	if st["authenticated"] != true || dig(st, "user", "username") != "system:serviceaccount:default:robot" ||
		!strings.Contains(mustString(t, st), "system:authenticated") || dig(st, "audiences").([]any)[0] != DefaultIssuer {
		t.Fatalf("valid: %v", st)
	}
	// other audiences: asked for, or not
	vault := issue(t, admin, map[string]any{"audiences": []any{"vault"}})
	if st := reviewToken(t, admin, vault, "vault"); st["authenticated"] != true || dig(st, "audiences").([]any)[0] != "vault" {
		t.Fatalf("vault: %v", st)
	}
	if st := reviewToken(t, admin, vault); st["authenticated"] == true || st["error"] == "" {
		t.Fatalf("vault for the API: %v", st)
	}
	// expired
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if st := reviewToken(t, admin, tok); st["authenticated"] == true || !strings.Contains(st["error"].(string), "expired") {
		t.Fatalf("expired: %v", st)
	}
	s.now = time.Now
	// forged: our issuer, another key
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	forged, _ := satoken.Sign(other, satoken.Claims{Issuer: DefaultIssuer})
	if st := reviewToken(t, admin, forged); st["authenticated"] == true || !strings.Contains(st["error"].(string), "unknown key") {
		t.Fatalf("forged: %v", st)
	}
	if st := reviewToken(t, admin, "not-a-token"); st["authenticated"] == true || st["error"] == "" {
		t.Fatalf("garbage: %v", st)
	}
	// no token; asked by someone without the right
	expect(t, do(t, admin, http.MethodPost, tokenReviews, map[string]any{"spec": map[string]any{}}), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, as("alice"), http.MethodPost, tokenReviews, map[string]any{"spec": map[string]any{"token": tok}}), 403, metav1.StatusReasonForbidden)
}

func TestTokenReviewDisabled(t *testing.T) {
	_, h := testServer(t)
	st := reviewToken(t, h, "x")
	if st["authenticated"] == true || !strings.Contains(st["error"].(string), "not enabled") {
		t.Fatalf("%v", st)
	}
}

func mustString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestIssuerDiscovery(t *testing.T) {
	s, admin, as, key := tokenServer(t)
	m := expect(t, do(t, admin, http.MethodGet, OIDCConfigPath, nil), 200, "")
	if m["issuer"] != DefaultIssuer || m["jwks_uri"] != DefaultIssuer+JWKSPath || dig(m, "id_token_signing_alg_values_supported").([]any)[0] != "ES256" {
		t.Fatalf("config: %v", m)
	}
	// a pod's account may read them (the conformance test does); others not
	sa := as("system:serviceaccount:default:robot", "system:serviceaccounts", "system:serviceaccounts:default")
	eventuallyRBAC(t, "the discovery binding", func() bool { return do(t, sa, http.MethodGet, JWKSPath, nil).Code == 200 })
	expect(t, do(t, as("alice"), http.MethodGet, OIDCConfigPath, nil), 403, metav1.StatusReasonForbidden)

	// another server's key, published, verifies too and is listed
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err := newKeySet(s.st, &other.PublicKey, s.now).publish(); err != nil {
		t.Fatal(err)
	}
	rec := do(t, sa, http.MethodGet, JWKSPath, nil)
	if rec.Header().Get("Content-Type") != "application/jwk-set+json" {
		t.Fatalf("type %q", rec.Header().Get("Content-Type"))
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &set); err != nil || len(set.Keys) != 2 {
		t.Fatalf("jwks %s %v", rec.Body, err)
	}
	// the JWKS's keys verify the tokens issued
	tok := issue(t, admin, map[string]any{})
	verified := 0
	for _, k := range set.Keys {
		if pub := jwkKey(t, k); satoken.KeyID(pub) == k.Kid {
			if _, err := satoken.Verify(pub, tok); err == nil {
				verified++
			}
		}
	}
	if verified != 1 || satoken.KeyIDOf(tok) != satoken.KeyID(&key.PublicKey) {
		t.Fatalf("verified by %d keys", verified)
	}
	c, _ := satoken.Peek(tok)
	c.ID = "other"
	byOther, _ := satoken.Sign(other, c)
	if rec := bearer(s, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", byOther); rec.Code != 201 {
		t.Fatalf("a token another server signed: %d %s", rec.Code, rec.Body)
	}
}

func jwkKey(t *testing.T, k jwk) *ecdsa.PublicKey {
	t.Helper()
	x, err1 := base64.RawURLEncoding.DecodeString(k.X)
	y, err2 := base64.RawURLEncoding.DecodeString(k.Y)
	if err1 != nil || err2 != nil || k.Kty != "EC" || k.Crv != "P-256" || k.Alg != "ES256" || k.Use != "sig" {
		t.Fatalf("jwk %+v", k)
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
}

func TestIssuerDiscoveryDisabled(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodGet, OIDCConfigPath, nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, JWKSPath, nil), 404, metav1.StatusReasonNotFound)
}

func TestIssuerConfigured(t *testing.T) {
	c := ServiceAccountTokens{Issuer: "https://issuer.example/", JWKSURI: ""}
	if c.jwksURI() != "https://issuer.example"+JWKSPath {
		t.Fatal(c.jwksURI())
	}
	c.JWKSURI = "https://keys.example/jwks"
	if c.jwksURI() != c.JWKSURI {
		t.Fatal(c.jwksURI())
	}
	s, _ := testServer(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err := s.EnableServiceAccountTokens(ServiceAccountTokens{Key: key, JWKSURI: "http://plain"}); err == nil {
		t.Fatal("an http JWKS URI")
	}
	if err := s.EnableServiceAccountTokens(ServiceAccountTokens{}); err == nil {
		t.Fatal("no key")
	}
}

func TestKeySetLookup(t *testing.T) {
	s, _ := testServer(t)
	own, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Now()
	ks := newKeySet(s.st, &own.PublicKey, func() time.Time { return now })
	if ks.lookup(satoken.KeyID(&own.PublicKey)) == nil {
		t.Fatal("own key")
	}
	if ks.lookup(satoken.KeyID(&other.PublicKey)) != nil {
		t.Fatal("unknown key")
	}
	if err := newKeySet(s.st, &other.PublicKey, time.Now).publish(); err != nil {
		t.Fatal(err)
	}
	// read again at most once a second
	if ks.lookup(satoken.KeyID(&other.PublicKey)) != nil {
		t.Fatal("read the store again at once")
	}
	now = now.Add(saKeysRefresh)
	if ks.lookup(satoken.KeyID(&other.PublicKey)) == nil {
		t.Fatal("the published key")
	}
	// published twice is fine; junk under the prefix is skipped
	if err := ks.publish(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.Create(saKeysPrefix+"junk", []byte("nope")); err != nil {
		t.Fatal(err)
	}
	if keys, err := ks.all(); err != nil || len(keys) != 2 {
		t.Fatalf("%d keys, %v", len(keys), err)
	}
	if parsePublicKey([]byte("-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n")) != nil {
		t.Fatal("a bad key parsed")
	}
}

func TestLegacyTokenSecrets(t *testing.T) {
	s, admin, _, _ := tokenServer(t)
	secrets := "/api/v1/namespaces/default/secrets"
	secret := func(name, sa string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name, "annotations": map[string]any{corev1.ServiceAccountNameKey: sa}},
			"type": string(corev1.SecretTypeServiceAccountToken)}
	}
	m := expect(t, do(t, admin, http.MethodPost, secrets, secret("robot-token", "robot")), 201, "")
	data, _ := m["data"].(map[string]any)
	raw, _ := base64.StdEncoding.DecodeString(data[corev1.ServiceAccountTokenKey].(string))
	ns, _ := base64.StdEncoding.DecodeString(data[corev1.ServiceAccountNamespaceKey].(string))
	if len(raw) == 0 || string(ns) != "default" || dig(m, "metadata", "annotations", corev1.ServiceAccountUIDKey) == nil {
		t.Fatalf("filled: %v", m)
	}
	tok := string(raw)
	who := bearer(s, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", tok)
	if who.Code != 201 || !strings.Contains(who.Body.String(), "system:serviceaccount:default:robot") {
		t.Fatalf("legacy token: %d %s", who.Code, who.Body)
	}
	if st := reviewToken(t, admin, tok); st["authenticated"] != true {
		t.Fatalf("review: %v", st)
	}
	if st := reviewToken(t, admin, tok, "vault"); st["authenticated"] == true {
		t.Fatalf("legacy for vault: %v", st)
	}
	// an account that isn't there: left empty; no annotation: refused
	m = expect(t, do(t, admin, http.MethodPost, secrets, secret("ghost-token", "ghost")), 201, "")
	if m["data"] != nil {
		t.Fatalf("filled for no account: %v", m["data"])
	}
	expect(t, do(t, admin, http.MethodPost, secrets, map[string]any{"metadata": map[string]any{"name": "bad"},
		"type": string(corev1.SecretTypeServiceAccountToken)}), 422, metav1.StatusReasonInvalid)
	// the secret changed, or gone: the token is no longer good
	expect(t, do(t, admin, http.MethodPatch, secrets+"/robot-token", `{"data":{"token":"`+base64.StdEncoding.EncodeToString([]byte("x"))+`"}}`,
		"Content-Type", mergePatch), 200, "")
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 401 {
		t.Fatalf("a changed secret: %d", rec.Code)
	}
	expect(t, do(t, admin, http.MethodDelete, secrets+"/robot-token", nil), 200, "")
	if rec := bearer(s, http.MethodGet, "/api", tok); rec.Code != 401 {
		t.Fatalf("a deleted secret: %d", rec.Code)
	}
	// a token signed by no key of ours
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	forged, _ := satoken.SignLegacy(other, satoken.LegacyClaims{Issuer: satoken.LegacyIssuer, Namespace: "default",
		SecretName: "robot-token", ServiceAccountName: "robot"})
	if rec := bearer(s, http.MethodGet, "/api", forged); rec.Code != 401 {
		t.Fatalf("forged: %d", rec.Code)
	}
}

func TestLegacyTokenReplacedAccount(t *testing.T) {
	s, admin, _, _ := tokenServer(t)
	secrets := "/api/v1/namespaces/default/secrets"
	m := expect(t, do(t, admin, http.MethodPost, secrets, map[string]any{"metadata": map[string]any{"name": "t",
		"annotations": map[string]any{corev1.ServiceAccountNameKey: "robot"}}, "type": string(corev1.SecretTypeServiceAccountToken)}), 201, "")
	raw, _ := base64.StdEncoding.DecodeString(dig(m, "data", corev1.ServiceAccountTokenKey).(string))
	sas := "/api/v1/namespaces/default/serviceaccounts"
	expect(t, do(t, admin, http.MethodDelete, sas+"/robot", nil), 200, "")
	if rec := bearer(s, http.MethodGet, "/api", string(raw)); rec.Code != 401 {
		t.Fatalf("no account: %d", rec.Code)
	}
	expect(t, do(t, admin, http.MethodPost, sas, map[string]any{"metadata": map[string]any{"name": "robot"}}), 201, "")
	if rec := bearer(s, http.MethodGet, "/api", string(raw)); rec.Code != 401 {
		t.Fatalf("a new account of that name: %d", rec.Code)
	}
	// a secret for the old account's uid stays empty
	m = expect(t, do(t, admin, http.MethodPost, secrets, map[string]any{"metadata": map[string]any{"name": "u",
		"annotations": map[string]any{corev1.ServiceAccountNameKey: "robot", corev1.ServiceAccountUIDKey: "old"}},
		"type": string(corev1.SecretTypeServiceAccountToken)}), 201, "")
	if m["data"] != nil {
		t.Fatalf("filled for another uid: %v", m["data"])
	}
}
