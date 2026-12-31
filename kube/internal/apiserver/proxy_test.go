package apiserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// proxyBackend is a backend that echoes each request (method, host it
// was dialed at, path, query, body), reached whatever address the proxy
// dials; dialed records those addresses.
func proxyBackend(t *testing.T) (dialed func() []string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, r.Method+" "+r.URL.Path+" "+r.URL.RawQuery+" "+string(b))
	}))
	t.Cleanup(srv.Close)
	var mu sync.Mutex
	var addrs []string
	old := proxyTransport
	proxyTransport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		addrs = append(addrs, addr)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}}
	t.Cleanup(func() { proxyTransport = old })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), addrs...)
	}
}

func TestPodProxy(t *testing.T) {
	_, h := testServer(t)
	dialed := proxyBackend(t)
	expect(t, do(t, h, http.MethodPost, podsPath, pod("web", map[string]any{"name": "c", "image": "i",
		"ports": []map[string]any{{"containerPort": 8080}}})), 201, "")
	expect(t, do(t, h, http.MethodGet, podsPath+"/web/proxy/", nil), 400, metav1.StatusReasonBadRequest) // no IP yet
	expect(t, do(t, h, http.MethodPatch, podsPath+"/web/status", `{"status":{"podIP":"10.42.0.7"}}`,
		"Content-Type", mergePatch), 200, "")

	for _, c := range []struct{ method, path, body, want, addr string }{
		{http.MethodGet, "/web/proxy/some/path/?x=1", "", "GET /some/path/ x=1 ", "10.42.0.7:8080"},
		{http.MethodPost, "/web:81/proxy/a", "hi", "POST /a  hi", "10.42.0.7:81"},
		{http.MethodDelete, "/http:web:82/proxy/", "", "DELETE /  ", "10.42.0.7:82"},
		{http.MethodPut, "/web/proxy/deep/er", "b", "PUT /deep/er  b", "10.42.0.7:8080"},
	} {
		rec := do(t, h, c.method, podsPath+c.path, c.body)
		if rec.Code != http.StatusOK || rec.Body.String() != c.want {
			t.Fatalf("%s %s: %d %q, want %q", c.method, c.path, rec.Code, rec.Body.String(), c.want)
		}
		if d := dialed(); d[len(d)-1] != c.addr {
			t.Fatalf("%s %s dialed %v, want %s", c.method, c.path, d, c.addr)
		}
	}
	// the path NAME/proxy, without a slash, redirects as kube-apiserver's
	if rec := do(t, h, http.MethodGet, podsPath+"/web/proxy", nil); rec.Code != http.StatusMovedPermanently {
		t.Fatalf("NAME/proxy: %d %s", rec.Code, rec.Body.String())
	}
	expect(t, do(t, h, http.MethodGet, podsPath+"/nosuch/proxy/", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, podsPath+"/ftp:web:1/proxy/", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, "TRACE", podsPath+"/web/proxy/", nil), 405, metav1.StatusReasonMethodNotAllowed)
}

func TestServiceProxy(t *testing.T) {
	_, h := testServer(t)
	dialed := proxyBackend(t)
	expect(t, do(t, h, http.MethodPost, svcPath, map[string]any{"metadata": map[string]any{"name": "web"},
		"spec": map[string]any{"selector": map[string]string{"app": "web"}, "ports": []map[string]any{
			{"name": "http", "port": 80, "targetPort": 8080}, {"name": "alt", "port": 81, "targetPort": 9090}}}}), 201, "")
	expect(t, do(t, h, http.MethodGet, svcPath+"/web/proxy/", nil), 503, metav1.StatusReasonServiceUnavailable)
	expect(t, do(t, h, http.MethodPost, slicePath, map[string]any{"metadata": map[string]any{"name": "web-a",
		"labels": map[string]string{"kubernetes.io/service-name": "web"}}, "addressType": "IPv4",
		"ports": []map[string]any{{"name": "http", "port": 8080}, {"name": "alt", "port": 9090}},
		"endpoints": []map[string]any{
			{"addresses": []string{"10.42.1.5"}, "conditions": map[string]any{"ready": true}},
			{"addresses": []string{"10.42.1.6"}, "conditions": map[string]any{"ready": false}}}}), 201, "")

	for _, c := range []struct{ name, addr string }{
		{"web", ""}, // the unnamed port: none
		{"web:http", "10.42.1.5:8080"},
		{"web:80", "10.42.1.5:8080"},
		{"https:web:alt", "10.42.1.5:9090"},
	} {
		rec := do(t, h, http.MethodGet, svcPath+"/"+c.name+"/proxy/x", nil)
		if c.addr == "" {
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body.String())
			}
			continue
		}
		d := dialed()
		if strings.HasPrefix(c.name, "https:") { // a TLS handshake with a plain server fails, but dials the endpoint
			if rec.Code != http.StatusServiceUnavailable || d[len(d)-1] != c.addr {
				t.Fatalf("%s: %d %s, dialed %v", c.name, rec.Code, rec.Body.String(), d)
			}
			continue
		}
		if rec.Code != http.StatusOK || rec.Body.String() != "GET /x  " || d[len(d)-1] != c.addr {
			t.Fatalf("%s: %d %q, dialed %v", c.name, rec.Code, rec.Body.String(), d)
		}
	}
	expect(t, do(t, h, http.MethodGet, svcPath+"/web:99/proxy/", nil), 503, metav1.StatusReasonServiceUnavailable)
	expect(t, do(t, h, http.MethodGet, svcPath+"/nosuch/proxy/", nil), 404, metav1.StatusReasonNotFound)
}

func TestNodeProxyLocation(t *testing.T) {
	s, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/nodes", map[string]any{"metadata": map[string]any{"name": "n1"},
		"status": map[string]any{"addresses": []map[string]any{{"type": "InternalIP", "address": "192.0.2.4"}}}}), 201, "")
	res := s.byGV[corev1.SchemeGroupVersion]["nodes"]
	for _, c := range []struct{ name, want string }{
		{"n1", "https://192.0.2.4:10250"},
		{"n1:4194", "https://192.0.2.4:4194"},
		{"http:n1:80", "http://192.0.2.4:80"},
	} {
		loc, _, err := s.proxyLocation(target{res: res, name: c.name, sub: "proxy"})
		if err != nil || loc.String() != c.want {
			t.Fatalf("%s: %v %v, want %s", c.name, loc, err, c.want)
		}
	}
	if _, _, err := s.proxyLocation(target{res: res, name: "nosuch", sub: "proxy"}); err == nil {
		t.Fatal("a missing node's proxy has a location")
	}
	// routed: nodes/NAME/proxy/PATH
	if tg, err := s.route("/api/v1/nodes/n1/proxy/metrics/x"); err != nil || tg.name != "n1" || tg.sub != "proxy" {
		t.Fatalf("route: %+v %v", tg, err)
	}
	if _, err := s.route("/api/v1/nodes/n1/status/x"); err == nil {
		t.Fatal("a path past a subresource other than proxy routed")
	}
}

// A write to a built-in kind's /status keeps the labels and annotations
// it brings, not its spec (conformance's service status lifecycle).
func TestStatusWriteMetadata(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, svcPath, svc("st", web(80))), 201, "")
	m := expect(t, do(t, h, http.MethodPatch, svcPath+"/st/status", `{"metadata":{"annotations":{"patchedstatus":"true"},"labels":{"l":"v"}},`+
		`"spec":{"ports":[{"port":81}]},"status":{"loadBalancer":{"ingress":[{"ip":"203.0.113.1"}]}}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "metadata", "annotations", "patchedstatus") != "true" || dig(m, "metadata", "labels", "l") != "v" ||
		port0(m)["port"] != 80.0 || dig(m, "status", "loadBalancer", "ingress").([]any)[0].(map[string]any)["ip"] != "203.0.113.1" {
		t.Fatalf("status write: %v", m)
	}
}

func TestProxyPath(t *testing.T) {
	for in, want := range map[string]string{
		"/api/v1/namespaces/a/pods/p/proxy":        "",
		"/api/v1/namespaces/a/pods/p/proxy/":       "",
		"/api/v1/namespaces/a/pods/p/proxy/x/y/":   "x/y/",
		"/api/v1/namespaces/a/services/s/proxy/z":  "z",
		"/api/v1/nodes/n/proxy/proxy/logs/kubelet": "proxy/logs/kubelet",
	} {
		if got := proxyPath(in); got != want {
			t.Errorf("proxyPath(%s) = %q, want %q", in, got, want)
		}
	}
}
