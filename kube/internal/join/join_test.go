package join

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/pki"
)

func TestTokens(t *testing.T) {
	dir := t.TempDir()
	tk := NewTokens(dir)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tk.Now = func() time.Time { return now }
	if _, err := tk.Create(0); err == nil {
		t.Error("a token that never lasts")
	}
	a, err := tk.Create(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseToken(a.String()); err != nil || !tk.Valid(a) {
		t.Fatalf("%s: %v", a, err)
	}
	if tk.Valid(Token{a.ID, strings.Repeat("0", 16)}) || tk.Valid(Token{"zzzzzz", a.Secret}) {
		t.Error("a wrong secret or ID")
	}
	b, _ := os.ReadFile(filepath.Join(dir, TokenFile))
	if strings.Contains(string(b), a.Secret) {
		t.Error("the secret is stored")
	}
	if fi, _ := os.Stat(filepath.Join(dir, TokenFile)); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	now = now.Add(2 * time.Hour)
	if tk.Valid(a) {
		t.Error("an expired token")
	}
	c, _ := tk.Create(time.Hour)
	recs, _ := tk.List()
	if len(recs) != 1 || recs[0].ID != c.ID {
		t.Fatalf("expired kept: %v", recs)
	}
	if ok, err := tk.Delete(c.ID); !ok || err != nil || tk.Valid(c) {
		t.Fatalf("delete %v %v", ok, err)
	}
	if ok, _ := tk.Delete(c.ID); ok {
		t.Error("deleted twice")
	}
	for _, bad := range []string{"", "abcdef", "ABCDEF.0123456789abcdef", "abcdef.0123456789abcde"} {
		if _, err := ParseToken(bad); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, TokenFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tk.Create(time.Hour); err == nil || tk.Valid(c) {
		t.Error("a broken file")
	}
}

type fixture struct {
	srv    *httptest.Server
	certs  *pki.PKI
	tokens *Tokens
	hash   string
}

func newFixture(t *testing.T) *fixture {
	dir := t.TempDir()
	certs := pki.New(filepath.Join(dir, "pki"))
	if err := certs.Ensure([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	conf, err := certs.ServerTLS()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{certs: certs, tokens: NewTokens(dir)}
	f.srv = httptest.NewUnstartedServer(Handler(f.tokens, certs, t.Logf))
	f.srv.TLS = conf
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	ca, _ := certs.CAPEM()
	if f.hash, err = CAHash(ca); err != nil {
		t.Fatal(err)
	}
	return f
}

// clientWith is an HTTP client presenting cert, trusting the CA.
func (f *fixture) clientWith(t *testing.T, cert tls.Certificate) *http.Client {
	ca, _ := f.certs.CAPEM()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}}}}
}

func TestJoin(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tok, _ := f.tokens.Create(time.Hour)
	ips := []net.IP{net.ParseIP("192.0.2.7")}
	creds, err := Client{Server: f.srv.URL, Token: tok.String(), CAHash: f.hash}.Sign(ctx, "n1", ips, nil)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := creds.TLSCertificate()
	if err != nil {
		t.Fatal(err)
	}
	if cert.Leaf.Subject.CommonName != "system:node:n1" {
		t.Fatalf("subject %v", cert.Leaf.Subject)
	}
	ca, _ := f.certs.CAPEM()
	if string(creds.CA) != string(ca) {
		t.Error("CA")
	}
	for name, c := range map[string]Client{
		"wrong pin":   {Server: f.srv.URL, Token: tok.String(), CAHash: "sha256:00"},
		"no pin":      {Server: f.srv.URL, Token: tok.String()},
		"bad token":   {Server: f.srv.URL, Token: "abcdef.0123456789abcdef", CAHash: f.hash},
		"no token":    {Server: f.srv.URL, CAHash: f.hash},
		"not a token": {Server: f.srv.URL, Token: "nope", CAHash: f.hash},
		"no server":   {Server: "https://127.0.0.1:1", Token: tok.String(), CAHash: f.hash},
	} {
		if _, err := c.Sign(ctx, "n2", ips, nil); err == nil {
			t.Errorf("%s: joined", name)
		}
	}
	if _, err := (Client{Server: f.srv.URL, Token: tok.String(), CAHash: f.hash}).Sign(ctx, "Bad_Name", ips, nil); err == nil || !strings.Contains(err.Error(), "node name") {
		t.Errorf("bad name: %v", err)
	}
	// the node renews its own certificate with it, but not another's
	self := Client{Server: f.srv.URL, HTTP: f.clientWith(t, cert)}
	if _, err := self.Sign(ctx, "n1", ips, nil); err != nil {
		t.Errorf("renew: %v", err)
	}
	if _, err := self.Sign(ctx, "n2", ips, nil); err == nil || !strings.Contains(err.Error(), "may not") {
		t.Errorf("another node's: %v", err)
	}
	// so does the admin, for any node
	adminTLS, err := f.certs.AdminTLS()
	if err != nil {
		t.Fatal(err)
	}
	admin := Client{Server: f.srv.URL, HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: adminTLS}}}
	if _, err := admin.Sign(ctx, "n3", ips, nil); err != nil {
		t.Errorf("admin: %v", err)
	}
}

func TestHandlerRequests(t *testing.T) {
	f := newFixture(t)
	tok, _ := f.tokens.Create(time.Hour)
	hc := f.srv.Client()
	for name, body := range map[string]string{
		"not JSON":    "{",
		"not PEM":     `{"nodeName":"n1","csr":"nope"}`,
		"not a CSR":   `{"nodeName":"n1","csr":"` + strings.ReplaceAll(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: []byte{1}})), "\n", `\n`) + `"}`,
		"another PEM": `{"nodeName":"n1","csr":"` + strings.ReplaceAll(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}})), "\n", `\n`) + `"}`,
	} {
		req, _ := http.NewRequest(http.MethodPost, f.srv.URL+SignPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok.String())
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %s", name, resp.Status)
		}
	}
	if _, err := CAHash([]byte("nope")); err == nil {
		t.Error("hash of nothing")
	}
	if _, err := CAHash(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}})); err == nil {
		t.Error("hash of a bad certificate")
	}
}
