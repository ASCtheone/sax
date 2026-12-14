package networks

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

func TestCreateCredValidation(t *testing.T) {
	m, _ := newTestNets(t)
	for name, opts := range map[string]map[string]string{
		"no-allow": {OptEgressCreds: "api.test"},
		"bad":      {OptEgressAllow: "", OptEgressCreds: "http://api.test"},
		"port":     {OptEgressAllow: "", OptEgressCreds: "api.test:0"},
	} {
		if _, err := m.Create(network.CreateRequest{Name: name, Internal: true, Options: opts}); errs.Status(err) != 400 {
			t.Errorf("%s: %v, want 400", name, err)
		}
	}
	n, err := m.Create(network.CreateRequest{Name: "ok", Internal: true,
		Options: map[string]string{OptEgressAllow: "api.test", OptEgressCreds: "API.test, b.test:8443"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := credTargetsOf(n); strings.Join(got, ",") != "api.test:443,b.test:8443" {
		t.Errorf("targets %v", got)
	}
}

func TestSetCredentialsRefuses(t *testing.T) {
	m, _ := newTestNets(t)
	plain, _ := m.Create(network.CreateRequest{Name: "plain", Internal: true, Options: map[string]string{OptEgressAllow: ""}})
	sbx, _ := m.Create(network.CreateRequest{Name: "sbx", Internal: true,
		Options: map[string]string{OptEgressAllow: "", OptEgressCreds: "a.test,b.test"}})
	cred := func(h string) egress.Credential {
		return egress.Credential{Host: h, Port: 443, Header: "Authorization", Value: "Bearer x"}
	}
	for name, c := range map[string]struct {
		ref   string
		creds []egress.Credential
	}{
		"no option":   {plain.Name, []egress.Credential{cred("a.test")}},
		"not listed":  {sbx.Name, []egress.Credential{cred("a.test"), cred("b.test"), cred("c.test")}},
		"missing one": {sbx.Name, []egress.Credential{cred("a.test")}},
		"bad value":   {sbx.Name, []egress.Credential{cred("a.test"), {Host: "b.test", Port: 443, Header: "Authorization", Value: "x\ny"}}},
	} {
		if _, err := m.SetCredentials(c.ref, c.creds); errs.Status(err) != 400 {
			t.Errorf("%s: %v, want 400", name, err)
		}
	}
	if _, err := m.SetCredentials("nope", nil); !errs.IsNotFound(err) {
		t.Errorf("unknown network: %v", err)
	}
	// a refused request makes no CA
	if len(m.egr.cas) != 0 {
		t.Errorf("CAs made for refused requests: %d", len(m.egr.cas))
	}
	m.o.DeleteLink = func(string) error { return nil }
	if err := m.Remove(sbx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetCredentials(sbx.ID, []egress.Credential{cred("a.test"), cred("b.test")}); !errs.IsNotFound(err) {
		t.Errorf("removed network: %v", err)
	}
}

// credUpstream serves https on 127.0.0.1 with a certificate from its own
// CA, echoing the Authorization header.
func credUpstream(t *testing.T) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	ca, err := egress.NewCA("upstream")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("Authorization"))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, ca.Pool()
}

// viaProxy GETs https://target/ through the proxy at addr, trusting the
// CA in caFile; it returns the body or the CONNECT status line.
func viaProxy(t *testing.T, addr, target, caFile string) string {
	t.Helper()
	b, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		t.Fatal("no certificate in", caFile)
	}
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	line, _ := br.ReadString('\n')
	if !strings.Contains(line, " 200 ") {
		return strings.TrimSpace(line)
	}
	for l, _ := br.ReadString('\n'); strings.TrimSpace(l) != ""; l, _ = br.ReadString('\n') {
	}
	host, _, _ := net.SplitHostPort(target)
	tc := tls.Client(c, &tls.Config{ServerName: host, RootCAs: pool})
	fmt.Fprintf(tc, "GET / HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer fake\r\nConnection: close\r\n\r\n", target)
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		return "error: " + err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func TestCredentialsThroughTheProxy(t *testing.T) {
	up, roots := credUpstream(t)
	_, port, _ := net.SplitHostPort(up.Listener.Addr().String())
	target := "127.0.0.1:" + port
	m, _ := newTestNets(t)
	m.egr.upstreamRoots = roots
	m.egr.systemRoots = func() []byte { return []byte("# system roots\n") }
	ctx := context.Background()
	n, err := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("127.0.0.0/24", "127.0.0.1"),
		Options: map[string]string{OptEgressAllow: "127.0.0.1", OptEgressCreds: target}})
	if err != nil {
		t.Fatal(err)
	}
	cred := []egress.Credential{{Host: "127.0.0.1", Port: atoiT(t, port), Header: "Authorization", Value: "Bearer s3cret"}}
	files, err := m.SetCredentials("sbx", cred) // before a container joins
	if err != nil {
		t.Fatal(err)
	}
	bundle, _ := os.ReadFile(files.BundleFile)
	if !strings.HasPrefix(string(bundle), "# system roots\n") || !strings.Contains(string(bundle), files.CACert) {
		t.Errorf("bundle %q", bundle)
	}
	if blk, _ := pem.Decode([]byte(files.CACert)); blk == nil {
		t.Fatal("CACert isn't PEM")
	}
	if _, err := m.Attach(ctx, "c1", n, "eth0", netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	addr := m.EgressAddr(n.ID)
	if got := viaProxy(t, addr, target, files.CAFile); got != "Bearer s3cret" {
		t.Fatalf("upstream saw %q", got)
	}
	// set again, now that the proxy runs: the same CA, the new value
	cred[0].Value = "Bearer n3w"
	again, err := m.SetCredentials(n.ID, cred)
	if err != nil || again.CACert != files.CACert {
		t.Fatalf("CA changed or %v", err)
	}
	if got := viaProxy(t, addr, target, files.CAFile); got != "Bearer n3w" {
		t.Fatalf("after update, upstream saw %q", got)
	}

	// the engine restarts: the credential is gone, so the host is refused
	m.Close()
	m2, err := New(m.o)
	if err != nil {
		t.Fatal(err)
	}
	m2.egr.upstreamRoots = roots
	if _, err := m2.Attach(ctx, "c2", n, "eth1", netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	if got := viaProxy(t, m2.EgressAddr(n.ID), target, files.CAFile); !strings.Contains(got, "403") {
		t.Fatalf("after a restart: %q", got)
	}
	_ = m2.Detach(ctx, "c1", n, "eth0")
	_ = m2.Detach(ctx, "c2", n, "eth1")
	m2.o.DeleteLink = func(string) error { return nil }
	if err := m2.Remove(n); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(files.CAFile)); !os.IsNotExist(err) {
		t.Errorf("CA files left after remove: %v", err)
	}
	m2.Close()
}

func TestSystemRootsFirstFound(t *testing.T) {
	dir := t.TempDir()
	b := filepath.Join(dir, "b.pem")
	os.WriteFile(b, []byte("B"), 0o644)
	if got := string(readFirst([]string{filepath.Join(dir, "a.pem"), b})); got != "B" {
		t.Errorf("%q", got)
	}
	if readFirst([]string{filepath.Join(dir, "none")}) != nil {
		t.Error("no file, yet roots")
	}
}

func atoiT(t *testing.T, s string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscan(s, &n); err != nil {
		t.Fatal(err)
	}
	return n
}
