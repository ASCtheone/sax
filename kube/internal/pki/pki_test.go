package pki

import (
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
)

func certOf(t *testing.T, p *PKI, name string) *x509.Certificate {
	t.Helper()
	b, err := os.ReadFile(p.path(name))
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode(b)
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEnsure(t *testing.T) {
	p := New(filepath.Join(t.TempDir(), "pki"))
	if err := p.Ensure([]string{"k.example.com", "10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	ca, server, admin := certOf(t, p, CACert), certOf(t, p, ServerCert), certOf(t, p, AdminCert)
	if !ca.IsCA || server.CheckSignatureFrom(ca) != nil || admin.CheckSignatureFrom(ca) != nil {
		t.Fatal("not signed by the CA")
	}
	for _, h := range []string{"k.example.com", "10.0.0.5", "localhost", "127.0.0.1", "::1"} {
		if err := server.VerifyHostname(h); err != nil {
			t.Errorf("server certificate: %v", err)
		}
	}
	if admin.Subject.Organization[0] != AdminGroup || admin.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("admin %v %v", admin.Subject, admin.ExtKeyUsage)
	}
	if fi, _ := os.Stat(p.path(CAKey)); fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", fi.Mode())
	}
	// again: nothing changes
	if err := p.Ensure([]string{"k.example.com", "10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	if certOf(t, p, ServerCert).SerialNumber.Cmp(server.SerialNumber) != 0 || certOf(t, p, CACert).SerialNumber.Cmp(ca.SerialNumber) != 0 {
		t.Fatal("certificates reissued without cause")
	}
	// a new host: a new server certificate, same CA
	if err := p.Ensure([]string{"other.example.com"}); err != nil {
		t.Fatal(err)
	}
	if s2 := certOf(t, p, ServerCert); s2.SerialNumber.Cmp(server.SerialNumber) == 0 || s2.VerifyHostname("other.example.com") != nil {
		t.Fatal("server certificate not reissued for a new host")
	}
	if certOf(t, p, AdminCert).SerialNumber.Cmp(admin.SerialNumber) != 0 {
		t.Fatal("admin certificate reissued")
	}
	// close to the end: renewed
	p.Now = func() time.Time { return time.Now().Add(leafLifetime - renewBefore/2) }
	if err := p.Ensure([]string{"other.example.com"}); err != nil {
		t.Fatal(err)
	}
	if certOf(t, p, AdminCert).SerialNumber.Cmp(admin.SerialNumber) == 0 {
		t.Fatal("admin certificate not renewed")
	}
	p.Now = func() time.Time { return time.Now().Add(caLifetime) }
	if err := p.Ensure(nil); err != nil {
		t.Fatal(err)
	}
	if certOf(t, p, CACert).SerialNumber.Cmp(ca.SerialNumber) == 0 {
		t.Fatal("CA not renewed")
	}
	if certOf(t, p, AdminCert).CheckSignatureFrom(certOf(t, p, CACert)) != nil {
		t.Fatal("leaves not reissued by the new CA")
	}
}

func TestHandshakeAndKubeconfig(t *testing.T) {
	p := New(t.TempDir())
	if err := p.Ensure(nil); err != nil {
		t.Fatal(err)
	}
	serverTLS, err := p.ServerTLS()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.VerifiedChains) == 0 {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(r.TLS.VerifiedChains[0][0].Subject.CommonName))
	}))
	srv.TLS = serverTLS
	srv.StartTLS()
	defer srv.Close()
	adminTLS, err := p.AdminTLS()
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: adminTLS}}
	resp, err := client.Get("https://localhost:" + port)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 64)
	n, _ := resp.Body.Read(body)
	resp.Body.Close()
	if string(body[:n]) != "sax-k-admin" {
		t.Fatalf("client seen as %q", body[:n])
	}
	// without a client certificate: served, unauthenticated
	anon := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: adminTLS.RootCAs}}}
	if resp, err := anon.Get("https://127.0.0.1:" + port); err != nil || resp.StatusCode != 401 {
		t.Fatalf("anonymous: %v %v", resp, err)
	}
	kc, err := p.Kubeconfig("https://127.0.0.1:6443")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"server: https://127.0.0.1:6443", "certificate-authority-data: LS0t", "client-key-data: LS0t", "current-context: sax-k"} {
		if !strings.Contains(string(kc), want) {
			t.Errorf("kubeconfig lacks %q", want)
		}
	}
}

func TestErrors(t *testing.T) {
	dir := t.TempDir()
	p := New(filepath.Join(dir, "pki"))
	if _, err := p.ServerTLS(); err == nil {
		t.Error("ServerTLS without certificates")
	}
	if _, err := p.AdminTLS(); err == nil {
		t.Error("AdminTLS without certificates")
	}
	if _, err := p.Kubeconfig("x"); err == nil {
		t.Error("Kubeconfig without certificates")
	}
	if err := p.Ensure(nil); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p.path(CACert), []byte("junk"), 0o644)
	if err := p.Ensure(nil); err == nil {
		t.Error("Ensure with a broken CA")
	}
	if _, err := p.AdminTLS(); err == nil {
		t.Error("AdminTLS with a broken CA")
	}
	blocked := filepath.Join(dir, "file")
	os.WriteFile(blocked, nil, 0o644)
	if err := New(filepath.Join(blocked, "pki")).Ensure(nil); err == nil {
		t.Error("Ensure under a file")
	}
	if err := WriteFile(filepath.Join(dir, "missing", "x"), nil, 0o600); err == nil {
		t.Error("WriteFile in a missing directory")
	}
}
