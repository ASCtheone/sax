package apiserver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// metricsAgent is a node agent's /metrics/resource, giving what text
// says.
type metricsAgent struct {
	mu   sync.Mutex
	text string
	code int
}

func (a *metricsAgent) set(text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.text = text
}

func serveMetricsAgent(t *testing.T) (*metricsAgent, string, int) {
	a := &metricsAgent{code: 200}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.URL.Path != agentMetricsPath {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(a.code)
		_, _ = w.Write([]byte(a.text))
	}))
	t.Cleanup(srv.Close)
	h, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	return a, h, port
}

// exposition is an agent's text: the node's CPU seconds, and web's two
// containers', at ms.
func exposition(nodeCPU, appCPU, sideCPU float64, ms int64) string {
	return fmt.Sprintf(`# HELP container_cpu_usage_seconds_total [STABLE] Cumulative cpu time
# TYPE container_cpu_usage_seconds_total counter
container_cpu_usage_seconds_total{container="app",namespace="default",pod="web"} %[2]g %[4]d
container_cpu_usage_seconds_total{container="side",namespace="default",pod="web"} %[3]g %[4]d
container_cpu_usage_seconds_total{container="c",namespace="default",pod="other"} %[3]g %[4]d
container_memory_working_set_bytes{container="app",namespace="default",pod="web"} 1048576 %[4]d
container_memory_working_set_bytes{container="side",namespace="default",pod="web"} 2097152 %[4]d
container_memory_working_set_bytes{container="lost",namespace="default",pod="web"} 1 %[4]d
node_cpu_usage_seconds_total %[1]g %[4]d
node_memory_working_set_bytes 1073741824 %[4]d
scrape_error 0
`, nodeCPU, appCPU, sideCPU, ms)
}

func readyAgentNode(name, host string, port int, labels map[string]string) map[string]any {
	n := agentNode(name, []map[string]any{{"type": "InternalIP", "address": host}}, port)
	n["metadata"].(map[string]any)["labels"] = labels
	n["status"].(map[string]any)["conditions"] = []map[string]any{{"type": "Ready", "status": "True"}}
	return n
}

func TestMetricsAPI(t *testing.T) {
	s, h := testServer(t)
	agent, host, port := serveMetricsAgent(t)
	expect(t, do(t, h, http.MethodPost, nodesPath, readyAgentNode("n1", host, port, map[string]string{"zone": "a"})), 201, "")
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("down", []map[string]any{{"type": "InternalIP", "address": host}}, port)), 201, "")
	web := pod("web", map[string]any{"name": "app", "image": "i"}, map[string]any{"name": "side", "image": "i"})
	web["metadata"].(map[string]any)["labels"] = map[string]string{"app": "web"}
	expect(t, do(t, h, http.MethodPost, podsPath, web), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("other", map[string]any{"name": "c", "image": "i"})), 201, "")

	// one scrape is no rate yet
	t0 := time.Date(2026, 12, 29, 11, 59, 0, 0, time.UTC).UnixMilli()
	agent.set(exposition(100, 10, 1, t0))
	s.scrapeNodes(context.Background(), t.Logf)
	if items := dig(expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes", nil), 200, ""), "items"); fmt.Sprint(items) != "[]" {
		t.Fatalf("one scrape: %v", items)
	}
	// the same sample again (the agent's cache) changes nothing
	s.scrapeNodes(context.Background(), t.Logf)
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes/n1", nil), 404, metav1.StatusReasonNotFound)
	// ten seconds later: the node used 1.5 cores, app 250m, side 10m
	agent.set(exposition(115, 12.5, 1.1, t0+10_000))
	s.scrapeNodes(context.Background(), t.Logf)

	// kubectl top node: a list with a label selector, and one by name
	l := expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes?labelSelector=zone%3Da", nil), 200, "")
	if l["kind"] != "NodeMetricsList" || l["apiVersion"] != "metrics.k8s.io/v1beta1" {
		t.Fatalf("list %v", l)
	}
	items := l["items"].([]any)
	if len(items) != 1 || fmt.Sprint(dig(items[0].(map[string]any), "usage")) != "map[cpu:1500m memory:1Gi]" ||
		dig(items[0].(map[string]any), "window") != "10s" || dig(items[0].(map[string]any), "metadata", "labels", "zone") != "a" {
		t.Fatalf("node items %v", items)
	}
	n := expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes/n1", nil), 200, "")
	if n["kind"] != "NodeMetrics" || dig(n, "timestamp") != "2026-12-29T11:59:10Z" {
		t.Fatalf("node %v", n)
	}
	if items := dig(expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes?labelSelector=zone%3Db", nil), 200, ""), "items"); fmt.Sprint(items) != "[]" {
		t.Fatalf("another zone: %v", items)
	}

	// kubectl top pod: in a namespace with a selector, in all, by name
	p := expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/namespaces/default/pods?labelSelector=app%3Dweb", nil), 200, "")
	pods := p["items"].([]any)
	if p["kind"] != "PodMetricsList" || len(pods) != 1 {
		t.Fatalf("pods %v", p)
	}
	if got := fmt.Sprint(dig(pods[0].(map[string]any), "containers")); got != "[map[name:app usage:map[cpu:250m memory:1Mi]] map[name:side usage:map[cpu:10m memory:2Mi]]]" {
		t.Fatalf("containers %s", got)
	}
	if all := dig(expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/pods", nil), 200, ""), "items").([]any); len(all) != 2 {
		t.Fatalf("all pods %v", all)
	}
	one := expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/namespaces/default/pods/other", nil), 200, "")
	if one["kind"] != "PodMetrics" || dig(one, "metadata", "namespace") != "default" {
		t.Fatalf("pod %v", one)
	}
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/namespaces/kube-system/pods/other", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/namespaces/default/pods?labelSelector=%3D%3D", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes?labelSelector=%3D%3D", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/pods?watch=1", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodPost, "/apis/metrics.k8s.io/v1beta1/nodes", "{}"), 405, metav1.StatusReasonMethodNotAllowed)

	// discovery lists the group and its read-only kinds
	g := expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io", nil), 200, "")
	if dig(g, "preferredVersion", "version") != "v1beta1" {
		t.Fatalf("group %v", g)
	}
	rl := do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1", nil).Body.String()
	if !strings.Contains(rl, `{"name":"nodes","singularName":"","namespaced":false,"kind":"NodeMetrics","verbs":["get","list"]}`) ||
		!strings.Contains(rl, `{"name":"pods","singularName":"","namespaced":true,"kind":"PodMetrics","verbs":["get","list"]}`) {
		t.Fatalf("resources %s", rl)
	}

	// a node that stops answering drops out once its figures are stale
	agent.mu.Lock()
	agent.code = 500
	agent.mu.Unlock()
	s.scrapeNodes(context.Background(), t.Logf)
	now := s.now()
	s.now = func() time.Time { return now.Add(metricsStale + time.Second) }
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes/n1", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/namespaces/default/pods/web", nil), 404, metav1.StatusReasonNotFound)
	// and a deleted node is forgotten
	expect(t, do(t, h, http.MethodDelete, nodesPath+"/n1", nil), 200, "")
	s.scrapeNodes(context.Background(), t.Logf)
	if _, ok := s.metrics.nodes["n1"]; ok {
		t.Error("a deleted node's figures kept")
	}
}

func TestUsagePair(t *testing.T) {
	at := time.Unix(1000, 0)
	var u usagePair
	u = u.next(usagePoint{cpu: 5, at: at})
	if _, ok := u.rate(); ok {
		t.Fatal("a rate from one sample")
	}
	u = u.next(usagePoint{cpu: 6, mem: 9, at: at.Add(4 * time.Second)})
	if r, ok := u.rate(); !ok || r.cores != 0.25 || r.mem != 9 || r.window != 4*time.Second {
		t.Fatalf("rate %+v %v", r, ok)
	}
	if v := u.next(usagePoint{cpu: 7, at: at}); v != u {
		t.Error("an older sample counted")
	}
	// a restarted container's counter goes back: it starts over
	if _, ok := u.next(usagePoint{cpu: 1, at: at.Add(8 * time.Second)}).rate(); ok {
		t.Error("a rate across a restart")
	}
	// a node's failure is news once, until it changes or it works again
	var m metricsStore
	down := fmt.Errorf("refused")
	if !m.newFailure("n", down) || m.newFailure("n", down) || m.newFailure("n", nil) || !m.newFailure("n", down) {
		t.Error("failures logged more than once, or not again after working")
	}
}

func TestParsePromText(t *testing.T) {
	samples, err := parsePromText(strings.NewReader("# c\n\nm 1\nm{a=\"x\\\"y\\\\z\\n\", b=\"\"} 2.5 1000\n"))
	if err != nil || len(samples) != 2 {
		t.Fatalf("%v %v", samples, err)
	}
	if s := samples[1]; s.name != "m" || s.labels["a"] != "x\"y\\z\n" || s.labels["b"] != "" || s.value != 2.5 || s.time.UnixMilli() != 1000 {
		t.Errorf("%+v", s)
	}
	if !samples[0].time.IsZero() || samples[0].labels != nil {
		t.Errorf("%+v", samples[0])
	}
	for _, bad := range []string{"m", "{a=\"b\"} 1", "m{a} 1", "m{a=\"b} 1", "m x", "m 1 x", "m 1 2 3"} {
		if _, err := parsePromText(strings.NewReader(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestScrapeMetricsFollower(t *testing.T) {
	s, h := testServer(t)
	agent, host, port := serveMetricsAgent(t)
	agent.set(exposition(1, 1, 1, time.Now().UnixMilli()))
	expect(t, do(t, h, http.MethodPost, nodesPath, readyAgentNode("n1", host, port, nil)), 201, "")
	leader := false
	s.SetLeader(func() bool { return leader })
	scrapeFor := func() bool {
		s.scrapeRound(context.Background(), t.Logf)
		s.metrics.mu.Lock()
		defer s.metrics.mu.Unlock()
		_, ok := s.metrics.nodes["n1"]
		return ok
	}
	if scrapeFor() {
		t.Fatal("a follower nobody asked scraped")
	}
	do(t, h, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes", nil) // asked: it scrapes
	if !scrapeFor() {
		t.Fatal("an asked follower didn't scrape")
	}
	s.metrics.keepNodes(nil)
	s.now = func() time.Time { return time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC) } // long after
	leader = true
	if !scrapeFor() {
		t.Fatal("the leader didn't scrape")
	}
	if _, err := agentURL(&corev1.Node{}, "/"); err == nil {
		t.Error("a node without an address has a URL")
	}
}

func TestScrapeMetricsLoop(t *testing.T) {
	s, _ := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.ScrapeMetrics(ctx, 10*time.Millisecond, t.Logf)
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done
}
