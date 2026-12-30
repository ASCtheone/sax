package cli

import (
	"context"
	"crypto/x509"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/asc/sax/kube/internal/join"
	"github.com/asc/sax/kube/internal/pki"
)

func TestNodeCert(t *testing.T) {
	dir := t.TempDir()
	certs := pki.New(filepath.Join(dir, "pki"))
	if err := certs.Ensure([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	serverTLS, _ := certs.ServerTLS()
	signed := 0
	srv := httptest.NewUnstartedServer(join.Handler(join.NewTokens(dir), certs, func(string, ...any) { signed++ }))
	srv.TLS = serverTLS
	srv.StartTLS()
	defer srv.Close()
	ca, _ := certs.CAPEM()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	conf := &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{CAData: ca,
		CertFile: filepath.Join(dir, "pki", pki.AdminCert), KeyFile: filepath.Join(dir, "pki", pki.AdminKey)}}
	agentDir := filepath.Join(dir, "agent")
	now := time.Now()
	ctx := context.Background()
	c, err := nodeCert(ctx, conf, pool, agentDir, "n1", "192.0.2.5", now)
	if err != nil || c.Leaf.Subject.CommonName != "system:node:n1" || signed != 1 {
		t.Fatalf("%v %v %d", c, err, signed)
	}
	if fi, err := os.Stat(filepath.Join(agentDir, nodeKeyFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key %v %v", fi, err)
	}
	// kept while good
	if _, err := nodeCert(ctx, conf, pool, agentDir, "n1", "192.0.2.5", now); err != nil || signed != 1 {
		t.Fatalf("not kept: %v %d", err, signed)
	}
	// renewed for a new address, near its end, or another name
	for i, c := range []struct {
		name, ip string
		at       time.Time
	}{{"n1", "192.0.2.6", now}, {"n1", "192.0.2.6", now.Add(340 * 24 * time.Hour)}, {"n2", "192.0.2.6", now}} {
		if _, err := nodeCert(ctx, conf, pool, agentDir, c.name, c.ip, c.at); err != nil || signed != i+2 {
			t.Fatalf("%v: %v %d", c, err, signed)
		}
	}
	if nodeCertGood(nil, pool, "n1", "", now) {
		t.Error("no certificate is good")
	}
	// no credentials: refused
	bare := &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{CAData: ca}}
	if _, err := nodeCert(ctx, bare, pool, t.TempDir(), "n3", "", now); err == nil {
		t.Error("signed for no one")
	}
}
