package egress

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// tlsUpstream serves https for host with a certificate from its own CA,
// echoing the request's Authorization and Host; roots trust that CA.
func tlsUpstream(t *testing.T, host string) (srv *httptest.Server, roots *x509.CertPool) {
	t.Helper()
	ca, err := NewCA("upstream test CA")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf(host)
	if err != nil {
		t.Fatal(err)
	}
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("Authorization")+"|"+r.Header.Get("X-Api-Key")+"|"+r.Host+"|"+r.URL.Path)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, ca.Pool()
}

// credProxy serves a proxy allowing allowed.test that intercepts creds.
func credProxy(t *testing.T, roots *x509.CertPool, creds ...Credential) (*Proxy, *url.URL, *CA, *logSink) {
	t.Helper()
	ca, err := NewCA("sandbox test")
	if err != nil {
		t.Fatal(err)
	}
	logs := &logSink{}
	p := &Proxy{Policy: mustPolicy(t, "allowed.test,127.0.0.1"), Lookup: testLookup, Logf: logs.logf,
		DialTimeout: 2 * time.Second, UpstreamRoots: roots}
	if len(creds) > 0 {
		c, err := NewCredentials(ca, creds)
		if err != nil {
			t.Fatal(err)
		}
		p.SetCredentials(c)
	}
	return p, startProxyWith(t, p, MaxConns), ca, logs
}

// sandboxClient trusts only pool, through proxy.
func sandboxClient(proxy *url.URL, pool *x509.CertPool) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}}
}

func fetch(t *testing.T, c *http.Client, u string, hdr map[string]string) (int, string, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func TestInterceptAddsCredential(t *testing.T) {
	up, roots := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	_, proxy, ca, logs := credProxy(t, roots, Credential{Host: "allowed.test", Port: atoi(port), Header: "Authorization", Value: "Bearer s3cret"})
	c := sandboxClient(proxy, ca.Pool())
	// the sandbox's own Authorization is replaced, and a Host header can't
	// send the request elsewhere
	code, body, err := fetch(t, c, "https://allowed.test:"+port+"/user", map[string]string{"Authorization": "Bearer fake"})
	if err != nil || code != 200 {
		t.Fatalf("%d %q %v", code, body, err)
	}
	if want := "Bearer s3cret||allowed.test:" + port + "|/user"; body != want {
		t.Errorf("upstream saw %q, want %q", body, want)
	}
	if !logs.has("egress credential GET allowed.test:" + port) {
		t.Errorf("no decision logged: %v", logs.lines)
	}
	for _, l := range logs.lines {
		if strings.Contains(l, "s3cret") {
			t.Errorf("secret logged: %q", l)
		}
	}
}

func TestInterceptOtherHeader(t *testing.T) {
	up, roots := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	_, proxy, ca, _ := credProxy(t, roots, Credential{Host: "allowed.test", Port: atoi(port), Header: "x-api-key", Value: "k"})
	_, body, err := fetch(t, sandboxClient(proxy, ca.Pool()), "https://allowed.test:"+port+"/", nil)
	if err != nil || body != "|k|allowed.test:"+port+"|/" {
		t.Fatalf("%q %v", body, err)
	}
}

// A host without a credential stays a tunnel: the sandbox sees the
// upstream's own certificate, not one from the sandbox CA.
func TestNoCredentialStaysTunnelled(t *testing.T) {
	up, roots := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	_, proxy, ca, _ := credProxy(t, roots, Credential{Host: "allowed.test", Port: 1, Header: "Authorization", Value: "x"})
	if _, _, err := fetch(t, sandboxClient(proxy, ca.Pool()), "https://allowed.test:"+port+"/", nil); err == nil {
		t.Error("the sandbox CA was used for a host without a credential")
	}
	code, body, err := fetch(t, sandboxClient(proxy, roots), "https://allowed.test:"+port+"/", nil)
	if err != nil || code != 200 || body != "||allowed.test:"+port+"|/" {
		t.Fatalf("%d %q %v", code, body, err)
	}
}

// The credential only goes to an upstream that proves it is the host.
func TestInterceptVerifiesUpstream(t *testing.T) {
	up, _ := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	_, proxy, ca, _ := credProxy(t, x509.NewCertPool(), Credential{Host: "allowed.test", Port: atoi(port), Header: "Authorization", Value: "Bearer s3cret"})
	code, body, err := fetch(t, sandboxClient(proxy, ca.Pool()), "https://allowed.test:"+port+"/", nil)
	if err != nil || code != http.StatusBadGateway || strings.Contains(body, "s3cret") {
		t.Fatalf("%d %q %v", code, body, err)
	}
}

func TestSetCredentialsNilTunnels(t *testing.T) {
	up, roots := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	p, proxy, _, _ := credProxy(t, roots, Credential{Host: "allowed.test", Port: atoi(port), Header: "Authorization", Value: "x"})
	p.SetCredentials(nil)
	if code, _, err := fetch(t, sandboxClient(proxy, roots), "https://allowed.test:"+port+"/", nil); err != nil || code != 200 {
		t.Fatalf("%d %v", code, err)
	}
}

// Closing the proxy ends intercepted connections too.
func TestCloseEndsIntercepted(t *testing.T) {
	up, roots := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	p, proxy, ca, _ := credProxy(t, roots, Credential{Host: "allowed.test", Port: atoi(port), Header: "Authorization", Value: "x"})
	conn, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "CONNECT allowed.test:"+port+" HTTP/1.1\r\nHost: allowed.test:"+port+"\r\n\r\n")
	buf := make([]byte, 64)
	if n, _ := conn.Read(buf); !strings.Contains(string(buf[:n]), " 200 ") {
		t.Fatalf("connect: %q", buf[:n])
	}
	tc := tls.Client(conn, &tls.Config{ServerName: "allowed.test", RootCAs: ca.Pool()})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.Tunnels() == 1 })
	p.Close()
	_ = tc.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := tc.Read(buf); err == nil {
		t.Error("connection still open after Close")
	}
}

func TestNewCredentialsRefuses(t *testing.T) {
	ca, err := NewCA("t")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Credential{
		{Host: "", Port: 443, Header: "Authorization", Value: "x"},
		{Host: "bad host", Port: 443, Header: "Authorization", Value: "x"},
		{Host: "a.test", Port: 0, Header: "Authorization", Value: "x"},
		{Host: "a.test", Port: 443, Header: "Bad Header", Value: "x"},
		{Host: "a.test", Port: 443, Header: "Authorization", Value: "x\r\nX-Evil: 1"},
		{Host: "a.test", Port: 443, Header: "Authorization", Value: ""},
		{Host: "a.test", Port: 443, Header: "Host", Value: "x"},
	} {
		if _, err := NewCredentials(ca, []Credential{c}); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	dup := Credential{Host: "a.test", Port: 443, Header: "Authorization", Value: "x"}
	if _, err := NewCredentials(ca, []Credential{dup, dup}); err == nil {
		t.Error("two credentials for one host accepted")
	}
	c, err := NewCredentials(ca, []Credential{{Host: "A.Test.", Port: 443, Header: "authorization", Value: "x"}})
	if err != nil || c.lookup("a.test", 443) == nil {
		t.Errorf("normalized host: %v", err)
	}
}

func TestCALeafCached(t *testing.T) {
	ca, err := NewCA("t")
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCredentials(ca, []Credential{{Host: "a.test", Port: 443, Header: "Authorization", Value: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	l1, err := c.leaf("a.test")
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := c.leaf("a.test")
	if l1 != l2 {
		t.Error("leaf not cached")
	}
	x, _ := x509.ParseCertificate(l1.Certificate[0])
	if _, err := x.Verify(x509.VerifyOptions{DNSName: "a.test", Roots: ca.Pool()}); err != nil {
		t.Error(err)
	}
	if !strings.Contains(string(ca.PEM()), "BEGIN CERTIFICATE") {
		t.Error("no PEM")
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// A CA made for some hosts can't vouch for any other: a sandbox that
// trusts it trusts it for those hosts only.
func TestCANameConstrained(t *testing.T) {
	ca, err := NewCA("t", "api.example.test", "10.1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	checkConstrained(t, ca, map[string]bool{"api.example.test": true, "10.1.2.3": true, "bank.test": false, "10.1.2.4": false})
	// a CA for names only can't sign for any address, and the other way
	names, _ := NewCA("t", "api.example.test")
	checkConstrained(t, names, map[string]bool{"api.example.test": true, "198.51.100.9": false, "::1": false})
	addrs, _ := NewCA("t", "203.0.113.5")
	checkConstrained(t, addrs, map[string]bool{"203.0.113.5": true, "evil.example.org": false})
}

func checkConstrained(t *testing.T, ca *CA, hosts map[string]bool) {
	t.Helper()
	for host, ok := range hosts {
		l, err := ca.Leaf(host)
		if err != nil {
			t.Fatal(err)
		}
		_, verr := l.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: ca.Pool()})
		if (verr == nil) != ok {
			t.Errorf("%s: verify %v, want ok %v", host, verr, ok)
		}
	}
}

// A CA lasts as long as its network: no expiry within years.
func TestCALongLived(t *testing.T) {
	ca, _ := NewCA("t", "a.test")
	if time.Until(ca.cert.NotAfter) < 5*365*24*time.Hour {
		t.Errorf("CA expires %v", ca.cert.NotAfter)
	}
}

func TestCheckCredentials(t *testing.T) {
	if err := CheckCredentials([]Credential{{Host: "a.test", Port: 443, Header: "Authorization", Value: "x\n"}}); err == nil {
		t.Error("bad value accepted")
	}
	if err := CheckCredentials([]Credential{{Host: "a.test", Port: 443, Header: "Authorization", Value: "x"}}); err != nil {
		t.Error(err)
	}
}

// Credentials the engine lost (it restarted) aren't replaced by a plain
// tunnel: their hosts are refused until the sandbox is re-run.
func TestWithheldRefused(t *testing.T) {
	up, roots := tlsUpstream(t, "allowed.test")
	port := portOf(t, up)
	p, proxy, _, logs := credProxy(t, roots)
	w, err := Withheld([]string{"allowed.test:" + port})
	if err != nil {
		t.Fatal(err)
	}
	p.SetCredentials(w)
	_, _, err = fetch(t, sandboxClient(proxy, roots), "https://allowed.test:"+port+"/", nil)
	if err == nil || !logs.has("re-run the sandbox") {
		t.Fatalf("withheld host reached: %v %v", err, logs.lines)
	}
	if _, err := Withheld([]string{"no port"}); err == nil {
		t.Error("bad target accepted")
	}
}
