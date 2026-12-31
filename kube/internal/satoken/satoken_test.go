package satoken

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

var now = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func claims() Claims {
	return Claims{Issuer: "https://kubernetes.default.svc.cluster.local", Subject: "system:serviceaccount:ns:robot",
		Audience: []string{"api"}, IssuedAt: now.Unix(), NotBefore: now.Unix(), Expiry: now.Add(time.Hour).Unix(), ID: "jti-1",
		Kubernetes: Kubernetes{Namespace: "ns", ServiceAccount: Ref{Name: "robot", UID: "sa-uid"}, Pod: &Ref{Name: "p", UID: "pod-uid"}}}
}

func TestSignVerify(t *testing.T) {
	k := testKey(t)
	tok, err := Sign(k, claims())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(tok, ".") != 2 {
		t.Fatalf("not a JWT: %s", tok)
	}
	got, err := Verify(&k.PublicKey, tok)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != "system:serviceaccount:ns:robot" || got.Kubernetes.Pod.UID != "pod-uid" || got.Audience[0] != "api" {
		t.Fatalf("claims %+v", got)
	}
	// another key's signature; a changed payload; garbage
	if _, err := Verify(&testKey(t).PublicKey, tok); err == nil {
		t.Error("another key verified it")
	}
	parts := strings.Split(tok, ".")
	c := claims()
	c.Subject = "system:serviceaccount:kube-system:admin"
	forged, _ := Sign(testKey(t), c)
	if _, err := Verify(&k.PublicKey, parts[0]+"."+strings.Split(forged, ".")[1]+"."+parts[2]); err == nil {
		t.Error("a changed payload verified")
	}
	for _, bad := range []string{"", "a.b", "a.b.c", parts[0] + "." + parts[1] + ".!!", "e30." + parts[1] + "." + parts[2]} {
		if _, err := Verify(&k.PublicKey, bad); err == nil {
			t.Errorf("%q verified", bad)
		}
	}
	// alg none is refused
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	if _, err := Verify(&k.PublicKey, none+"."+parts[1]+"."); err == nil {
		t.Error("alg none verified")
	}
}

func TestPeek(t *testing.T) {
	tok, _ := Sign(testKey(t), claims())
	c, ok := Peek(tok)
	if !ok || c.Issuer != claims().Issuer {
		t.Fatalf("%+v %v", c, ok)
	}
	for _, bad := range []string{"abc", "x.y.z", "a.e30"} {
		if _, ok := Peek(bad); ok {
			t.Errorf("%q peeked", bad)
		}
	}
}

func TestValidate(t *testing.T) {
	iss := claims().Issuer
	for name, tc := range map[string]struct {
		edit func(*Claims)
		at   time.Time
		ok   bool
	}{
		"valid":            {func(*Claims) {}, now.Add(time.Minute), true},
		"expired":          {func(*Claims) {}, now.Add(2 * time.Hour), false},
		"not yet":          {func(c *Claims) { c.NotBefore = now.Add(time.Hour).Unix() }, now, false},
		"skew allowed":     {func(c *Claims) { c.NotBefore = now.Add(30 * time.Second).Unix() }, now, true},
		"another issuer":   {func(c *Claims) { c.Issuer = "https://example.com" }, now, false},
		"another audience": {func(c *Claims) { c.Audience = []string{"vault"} }, now, false},
		"no expiry":        {func(c *Claims) { c.Expiry = 0 }, now, false},
		"not an account":   {func(c *Claims) { c.Kubernetes.ServiceAccount.Name = "" }, now, false},
	} {
		c := claims()
		tc.edit(&c)
		if err := Validate(c, iss, []string{"api", "other"}, tc.at); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestKeyID(t *testing.T) {
	k := testKey(t)
	if KeyID(&k.PublicKey) == KeyID(&testKey(t).PublicKey) || KeyID(&k.PublicKey) == "" {
		t.Fatal("key ids")
	}
}
