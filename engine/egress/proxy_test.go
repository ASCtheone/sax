package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSink) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

var testHosts = map[string][]netip.Addr{
	"allowed.test": {netip.MustParseAddr("127.0.0.1")},
	"private.test": {netip.MustParseAddr("10.0.0.1")},
	"mixed.test":   {netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("127.0.0.1")},
}

func testLookup(_ context.Context, host string) ([]netip.Addr, error) {
	if a, ok := testHosts[host]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

// startProxy serves a proxy whose policy lets in the *.test names and the
// loopback address the test upstreams listen on.
func startProxy(t *testing.T, spec string, clients netip.Prefix) (*url.URL, *logSink) {
	t.Helper()
	pol, err := ParsePolicy(spec)
	if err != nil {
		t.Fatal(err)
	}
	logs := &logSink{}
	p := &Proxy{Policy: pol, Clients: clients, Lookup: testLookup, Logf: logs.logf, DialTimeout: 2 * time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(p)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	u, _ := url.Parse("http://" + ln.Addr().String())
	return u, logs
}

func proxyClient(proxy *url.URL) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test upstream
	}}
}

func echoServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s path=%s pa=%q", r.Host, r.URL.Path, r.Header.Get("Proxy-Authorization"))
	}))
}

func portOf(t *testing.T, s *httptest.Server) string {
	t.Helper()
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func get(t *testing.T, c *http.Client, u string, hdr http.Header) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestForwardHTTP(t *testing.T) {
	up := echoServer()
	defer up.Close()
	port := portOf(t, up)
	proxy, logs := startProxy(t, "allowed.test private.test mixed.test 127.0.0.1", netip.Prefix{})
	c := proxyClient(proxy)

	code, body := get(t, c, "http://allowed.test:"+port+"/x", http.Header{"Proxy-Authorization": {"Basic c2VjcmV0"}})
	if code != 200 || body != `host=allowed.test:`+port+` path=/x pa=""` {
		t.Fatalf("allowed: %d %q", code, body)
	}
	if !logs.has("egress allow GET allowed.test:" + port) {
		t.Fatalf("no allow log: %v", logs.lines)
	}
	code, _ = get(t, c, "http://mixed.test:"+port+"/", nil) // skips the private address
	if code != 200 {
		t.Fatalf("mixed: %d", code)
	}
	tests := []struct {
		url  string
		code int
		body string
	}{
		{"http://denied.test:" + port + "/", 403, "not on the allow-list"},
		{"http://private.test:" + port + "/", 403, "private or blocked"},
		{"http://127.0.0.2:" + port + "/", 403, "not on the allow-list"},
	}
	for _, tt := range tests {
		code, body := get(t, c, tt.url, nil)
		if code != tt.code || !strings.Contains(body, tt.body) {
			t.Errorf("%s: %d %q", tt.url, code, body)
		}
	}
	if !logs.has("egress deny") {
		t.Fatal("no deny log")
	}
}

func TestForwardUpstreamErrors(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	proxy, _ := startProxy(t, "allowed.test nxdomain.test 127.0.0.1", netip.Prefix{})
	c := proxyClient(proxy)
	for _, u := range []string{
		fmt.Sprintf("http://allowed.test:%d/", closed), // refused
		"http://nxdomain.test/",                        // lookup fails
	} {
		if code, _ := get(t, c, u, nil); code != http.StatusBadGateway {
			t.Errorf("%s: code %d, want 502", u, code)
		}
	}
}

func TestNotAProxyRequest(t *testing.T) {
	proxy, _ := startProxy(t, "*", netip.Prefix{})
	resp, err := http.Get(proxy.String() + "/direct")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("code %d", resp.StatusCode)
	}
}

func TestConnectTLS(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "secure")
	}))
	defer up.Close()
	port := portOf(t, up)
	proxy, logs := startProxy(t, "allowed.test:"+port+" private.test 127.0.0.1", netip.Prefix{})
	c := proxyClient(proxy)
	if code, body := get(t, c, "https://allowed.test:"+port+"/", nil); code != 200 || body != "secure" {
		t.Fatalf("allowed: %d %q", code, body)
	}
	if !logs.has("egress allow CONNECT allowed.test:" + port) {
		t.Fatalf("logs: %v", logs.lines)
	}
	for _, u := range []string{"https://denied.test:" + port + "/", "https://private.test:" + port + "/"} {
		if code, body := get(t, c, u, nil); code != 0 || !strings.Contains(body, "Forbidden") {
			t.Errorf("%s: %d %q", u, code, body)
		}
	}
}

// rawConnect sends a CONNECT with early data and returns the status line
// and the connection.
func rawConnect(t *testing.T, proxy *url.URL, target, early string) (string, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n%s", target, target, early)
	br := bufio.NewReader(c)
	line, _ := br.ReadString('\n')
	return strings.TrimSpace(line), c, br
}

func TestConnectRawTunnel(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		c, err := up.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := bufio.NewReader(c).ReadString('\n')
		io.WriteString(c, "echo:"+b)
	}()
	proxy, _ := startProxy(t, "127.0.0.1", netip.Prefix{})
	line, c, br := rawConnect(t, proxy, up.Addr().String(), "early\n")
	defer c.Close()
	if line != "HTTP/1.1 200 Connection established" {
		t.Fatalf("status %q", line)
	}
	_, _ = br.ReadString('\n') // blank line
	got, _ := br.ReadString('\n')
	if got != "echo:early\n" {
		t.Fatalf("tunnel got %q", got)
	}
	line, c2, _ := rawConnect(t, proxy, "127.0.0.2:22", "")
	c2.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 403") {
		t.Fatalf("denied CONNECT: %q", line)
	}
	line, c3, _ := rawConnect(t, proxy, "nonsense", "")
	c3.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 403") {
		t.Fatalf("bad target: %q", line)
	}
}

func TestConnectUpstreamDown(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	proxy, _ := startProxy(t, "127.0.0.1", netip.Prefix{})
	line, c, _ := rawConnect(t, proxy, addr, "")
	c.Close()
	if !strings.HasPrefix(line, "HTTP/1.1 502") {
		t.Fatalf("status %q", line)
	}
}

func TestClientsOutsideSubnetDenied(t *testing.T) {
	up := echoServer()
	defer up.Close()
	proxy, logs := startProxy(t, "*, 127.0.0.1", netip.MustParsePrefix("10.88.0.0/24"))
	code, body := get(t, proxyClient(proxy), up.URL, nil)
	if code != 403 || !strings.Contains(body, "not in the sandbox network") {
		t.Fatalf("%d %q", code, body)
	}
	if !logs.has("not in the sandbox network") {
		t.Fatal("no log")
	}
	inside, _ := startProxy(t, "127.0.0.1", netip.MustParsePrefix("127.0.0.0/8"))
	if code, _ := get(t, proxyClient(inside), up.URL, nil); code != 200 {
		t.Fatalf("client inside the subnet: %d", code)
	}
}

func TestDeniedErrorAndSystemResolver(t *testing.T) {
	e := &DeniedError{Target: "x:1", Reason: "no"}
	if e.Error() != "egress to x:1 denied: no" {
		t.Fatal(e.Error())
	}
	p := &Proxy{}
	if a, err := p.resolve(context.Background(), "127.0.0.1"); err != nil || a[0].String() != "127.0.0.1" {
		t.Fatal(a, err)
	}
	if a, err := p.resolve(context.Background(), "localhost"); err != nil || len(a) == 0 {
		t.Fatal("system resolver:", a, err)
	}
}
