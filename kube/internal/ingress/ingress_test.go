package ingress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const controller = "k.sax.dev/ingress"

func ptr[T any](v T) *T { return &v }

func svc(name string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: corev1.ServiceSpec{Ports: ports}}
}

func slice(service, port string, portNum int32, ready bool, addrs ...string) *discoveryv1.EndpointSlice {
	s := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: service + "-x", Namespace: "default",
		Labels: map[string]string{discoveryv1.LabelServiceName: service}}, AddressType: discoveryv1.AddressTypeIPv4,
		Ports: []discoveryv1.EndpointPort{{Name: ptr(port), Port: ptr(portNum), Protocol: ptr(corev1.ProtocolTCP)}}}
	for _, a := range addrs {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{Addresses: []string{a}, Conditions: discoveryv1.EndpointConditions{Ready: ptr(ready)}})
	}
	return s
}

func path(p string, typ networkingv1.PathType, service string, port networkingv1.ServiceBackendPort) networkingv1.HTTPIngressPath {
	return networkingv1.HTTPIngressPath{Path: p, PathType: &typ, Backend: networkingv1.IngressBackend{
		Service: &networkingv1.IngressServiceBackend{Name: service, Port: port}}}
}

func ing(name, class string, age time.Duration, rules ...networkingv1.IngressRule) *networkingv1.Ingress {
	i := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default",
		CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(-age))}, Spec: networkingv1.IngressSpec{Rules: rules}}
	if class != "" {
		i.Spec.IngressClassName = ptr(class)
	}
	return i
}

func rule(host string, paths ...networkingv1.HTTPIngressPath) networkingv1.IngressRule {
	return networkingv1.IngressRule{Host: host, IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: paths}}}
}

var (
	http80 = networkingv1.ServiceBackendPort{Number: 80}
	named  = networkingv1.ServiceBackendPort{Name: "http"}
)

func objects() Objects {
	classes := []*networkingv1.IngressClass{
		{ObjectMeta: metav1.ObjectMeta{Name: "sax"}, Spec: networkingv1.IngressClassSpec{Controller: controller}},
		{ObjectMeta: metav1.ObjectMeta{Name: "other"}, Spec: networkingv1.IngressClassSpec{Controller: "example.com/lb"}},
	}
	web := corev1.ServicePort{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}
	return Objects{
		Classes:  classes,
		Services: []*corev1.Service{svc("web", web), svc("api", web), svc("docs", web), svc("empty", web), svc("old", web), svc("wild", web)},
		Slices: []*discoveryv1.EndpointSlice{slice("web", "http", 8080, true, "10.0.0.1", "10.0.0.2"), slice("api", "http", 9090, true, "10.0.1.1"),
			slice("docs", "http", 8000, true, "10.0.2.1"), slice("empty", "http", 80, false, "10.0.3.1"), slice("old", "http", 80, true, "10.0.4.1"),
			slice("wild", "http", 80, true, "10.0.5.1")},
		Ingresses: []*networkingv1.Ingress{
			ing("main", "sax", time.Hour, rule("app.example.com",
				path("/", networkingv1.PathTypePrefix, "web", http80),
				path("/api", networkingv1.PathTypePrefix, "api", named),
				path("/docs", networkingv1.PathTypeExact, "docs", http80),
				path("/empty", networkingv1.PathTypePrefix, "empty", http80),
				path("/missing", networkingv1.PathTypePrefix, "nope", http80))),
			// newer, so its / for app.example.com loses to main's
			ing("newer", "sax", time.Minute, rule("app.example.com", path("/", networkingv1.PathTypePrefix, "old", http80)),
				rule("", path("/any", networkingv1.PathTypePrefix, "docs", http80))),
			ing("wild", "sax", time.Minute, rule("*.example.com", path("/", networkingv1.PathTypePrefix, "wild", http80))),
			ing("theirs", "other", time.Hour, rule("other.test", path("/", networkingv1.PathTypePrefix, "web", http80))),
			ing("classless", "", time.Hour, rule("none.test", path("/", networkingv1.PathTypePrefix, "web", http80))),
		},
	}
}

func TestRoutes(t *testing.T) {
	tb := Build(objects(), controller)
	for _, c := range []struct{ host, path, want string }{
		{"app.example.com", "/", "default/web:80 [10.0.0.1:8080 10.0.0.2:8080]"},
		{"APP.example.com:8443", "/x", "default/web:80 [10.0.0.1:8080 10.0.0.2:8080]"},
		{"app.example.com", "/api", "default/api:http [10.0.1.1:9090]"},
		{"app.example.com", "/api/v1", "default/api:http [10.0.1.1:9090]"},
		{"app.example.com", "/apis", "default/web:80 [10.0.0.1:8080 10.0.0.2:8080]"},
		{"app.example.com", "/docs", "default/docs:80 [10.0.2.1:8000]"},
		{"app.example.com", "/docs/x", "default/web:80 [10.0.0.1:8080 10.0.0.2:8080]"},
		{"app.example.com", "/empty", "default/empty:80 []"},
		{"app.example.com", "/missing", "default/nope:80 []"},
		{"x.example.com", "/", "default/wild:80 [10.0.5.1:80]"},
		{"a.b.example.com", "/", "<nil>"}, // a wildcard is one label
		{"elsewhere.test", "/any/thing", "default/docs:80 [10.0.2.1:8000]"},
		{"elsewhere.test", "/", "<nil>"},
		{"other.test", "/", "<nil>"},
		{"none.test", "/", "<nil>"},
	} {
		b := tb.route(c.host, c.path)
		got := "<nil>"
		if b != nil {
			got = fmt.Sprintf("%s %v", b.name, b.addrs)
		}
		if got != c.want {
			t.Errorf("%s%s: %s, want %s", c.host, c.path, got, c.want)
		}
	}
	// a default backend takes what no rule does
	o := objects()
	d := ing("fallback", "sax", time.Minute)
	d.Spec.DefaultBackend = &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "docs", Port: http80}}
	o.Ingresses = append(o.Ingresses, d)
	if b := Build(o, controller).route("elsewhere.test", "/"); b == nil || b.name != "default/docs:80" {
		t.Errorf("default backend %v", b)
	}
	for in, want := range map[[2]string]bool{{"/foo", "/foo"}: true, {"/foo", "/foo/bar"}: true, {"/foo/", "/foo"}: true, {"/foo", "/foobar"}: false, {"/", "/x"}: true} {
		if prefixMatch(in[0], in[1]) != want {
			t.Errorf("prefixMatch%v", in)
		}
	}
}

func certPEM(t *testing.T, names ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
}

func TestServe(t *testing.T) {
	// a backend that says what it was asked
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s", r.Host, r.URL.Path, r.Header.Get("X-Forwarded-Proto"))
	}))
	t.Cleanup(backend.Close)
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	var pnum int32
	fmt.Sscan(port, &pnum)
	crt, key := certPEM(t, "app.example.com")
	wcrt, wkey := certPEM(t, "*.example.com")
	o := Objects{
		Classes:  []*networkingv1.IngressClass{{ObjectMeta: metav1.ObjectMeta{Name: "sax"}, Spec: networkingv1.IngressClassSpec{Controller: controller}}},
		Services: []*corev1.Service{svc("web", corev1.ServicePort{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP})},
		Slices:   []*discoveryv1.EndpointSlice{slice("web", "http", pnum, true, host)},
		Ingresses: []*networkingv1.Ingress{func() *networkingv1.Ingress {
			i := ing("main", "sax", time.Hour, rule("", path("/", networkingv1.PathTypePrefix, "web", http80)))
			i.Spec.TLS = []networkingv1.IngressTLS{{Hosts: []string{"app.example.com"}, SecretName: "app"}, {Hosts: []string{"*.example.com"}, SecretName: "wild"},
				{Hosts: []string{"broken.test"}, SecretName: "broken"}}
			return i
		}()},
		Secret: func(ns, name string) *corev1.Secret {
			switch name {
			case "app":
				return &corev1.Secret{Data: map[string][]byte{corev1.TLSCertKey: crt, corev1.TLSPrivateKeyKey: key}}
			case "wild":
				return &corev1.Secret{Data: map[string][]byte{corev1.TLSCertKey: wcrt, corev1.TLSPrivateKeyKey: wkey}}
			case "broken":
				return &corev1.Secret{Data: map[string][]byte{corev1.TLSCertKey: []byte("nope")}}
			}
			return nil
		},
	}
	var mu sync.Mutex
	var logs []string
	s, err := NewServer(func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(f, a...))
	})
	if err != nil {
		t.Fatal(err)
	}
	// nothing routed yet
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://app.example.com/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("empty table: %d", rec.Code)
	}
	s.SetTable(Build(o, controller))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpL, httpsL := freeAddr(t), freeAddr(t)
	s.Serve(ctx, httpL, httpsL)
	get := func(c *http.Client, u string) string {
		t.Helper()
		var body string
		deadline := time.Now().Add(5 * time.Second)
		for {
			resp, err := c.Get(u)
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				body = fmt.Sprintf("%d %s", resp.StatusCode, b)
				return body
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %v", u, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	plain := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
		DialContext: func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, httpL)
		}}}
	if got := get(plain, "http://app.example.com/x/y"); got != "200 app.example.com /x/y http" {
		t.Fatalf("http: %q", got)
	}
	served := func(sni string) *x509.Certificate {
		t.Helper()
		conn, err := tls.Dial("tcp", httpsL, &tls.Config{ServerName: sni, InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0]
	}
	for sni, want := range map[string]string{"app.example.com": "app.example.com", "x.example.com": "*.example.com",
		"broken.test": "sax k ingress default certificate", "unknown.test": "sax k ingress default certificate"} {
		if got := served(sni).Subject.CommonName; got != want {
			t.Errorf("%s: served %s, want %s", sni, got, want)
		}
	}
	pool := x509.NewCertPool()
	block, _ := pem.Decode(crt)
	c, _ := x509.ParseCertificate(block.Bytes)
	pool.AddCert(c)
	secure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, n, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, httpsL)
		}}}
	if got := get(secure, "https://app.example.com/z"); got != "200 app.example.com /z https" {
		t.Fatalf("https: %q", got)
	}
	// ACME challenges are answered on any host, before the rules
	o.Challenges = map[string]string{"tok1": "tok1.thumb"}
	s.SetTable(Build(o, controller))
	if got := get(plain, "http://anything.test/.well-known/acme-challenge/tok1"); got != "200 tok1.thumb" {
		t.Fatalf("challenge: %q", got)
	}
	if got := get(plain, "http://app.example.com/.well-known/acme-challenge/other"); got != "200 app.example.com /.well-known/acme-challenge/other http" {
		t.Fatalf("not a challenge: %q", got)
	}
	o.Challenges = nil
	// no endpoints: 503; a dead one: 502
	o.Slices = []*discoveryv1.EndpointSlice{slice("web", "http", pnum, false, host)}
	s.SetTable(Build(o, controller))
	if got := get(plain, "http://app.example.com/"); !strings.HasPrefix(got, "503 ") {
		t.Fatalf("no endpoints: %q", got)
	}
	o.Slices = []*discoveryv1.EndpointSlice{slice("web", "http", 1, true, "127.0.0.1")}
	s.SetTable(Build(o, controller))
	if got := get(plain, "http://app.example.com/"); !strings.HasPrefix(got, "502 ") {
		t.Fatalf("dead endpoint: %q", got)
	}
	// a port taken is logged, not fatal
	s.Serve(ctx, httpL, "")
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		all := strings.Join(logs, "\n")
		mu.Unlock()
		if strings.Contains(all, "not served") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("logs %s", all)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}
