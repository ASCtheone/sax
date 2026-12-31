package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDockerStatsUsage(t *testing.T) {
	read := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		stats map[string]uint64
		usage uint64
		ok    bool
		ws    uint64
		read  time.Time
	}{
		{"cgroup v2", map[string]uint64{"inactive_file": 300}, 1000, true, 700, read},
		{"cgroup v1", map[string]uint64{"total_inactive_file": 100}, 1000, true, 900, read},
		{"more inactive than used", map[string]uint64{"inactive_file": 2000}, 1000, true, 0, read},
		{"not running", nil, 0, false, 0, time.Time{}},
	} {
		var s dockerStats
		s.Read, s.MemoryStats.Usage, s.MemoryStats.Stats = tc.read, tc.usage, tc.stats
		s.CPUStats.CPUUsage.TotalUsage = 2_500_000_000
		u, ok := s.usage()
		if ok != tc.ok || ok && (u.WorkingSet != tc.ws || u.CPU != 2500*time.Millisecond || !u.Time.Equal(read)) {
			t.Errorf("%s: %+v %v", tc.name, u, ok)
		}
	}
}

// serveStats is an engine's Docker API answering stats only.
func serveStats(t *testing.T, h http.HandlerFunc) statsEngine {
	dir, err := os.MkdirTemp("", "sxs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return NewDockerEngine(sock, "").(statsEngine)
}

func TestDockerEngineStats(t *testing.T) {
	var query string
	e := serveStats(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1.44/containers/gone/stats" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
			return
		}
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"read":"2026-12-30T12:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1500000000}},
			"memory_stats":{"usage":4096,"stats":{"inactive_file":1024}}}`))
	})
	u, ok, err := e.Stats(context.Background(), "c1")
	if err != nil || !ok || u.CPU != 1500*time.Millisecond || u.WorkingSet != 3072 {
		t.Fatalf("stats %+v %v %v", u, ok, err)
	}
	if query != "one-shot=true&stream=false" {
		t.Errorf("query %q", query)
	}
	if _, _, err := e.Stats(context.Background(), "gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing container: %v", err)
	}
}

func TestParseNodeUsage(t *testing.T) {
	cpu, err := parseProcStatCPU([]byte("cpu  100 20 30 1000 50 5 5 10 7 0\ncpu0 1 2 3 4 5 6 7 8 0 0\n"))
	if err != nil || cpu != 1700*time.Millisecond { // 100+20+30+5+5+10 ticks
		t.Errorf("cpu %v %v", cpu, err)
	}
	for _, bad := range []string{"", "intr 1 2\n", "cpu 1 2 3 x 5 6 7 8\n"} {
		if _, err := parseProcStatCPU([]byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	ws, err := parseMeminfoWorkingSet([]byte("MemTotal:       1000 kB\nMemFree:         200 kB\nMemAvailable: 600 kB\nInactive(file):  300 kB\nHugePages_Total: 0\nweird\n"))
	if err != nil || ws != 500*1024 {
		t.Errorf("working set %v %v", ws, err)
	}
	if _, err := parseMeminfoWorkingSet([]byte("MemFree: 1 kB\n")); err == nil {
		t.Error("no MemTotal parsed")
	}
}

// statsFake is an engine with containers' usage: the Engine methods
// other than List are not called.
type statsFake struct {
	Engine
	mu     sync.Mutex
	states []ContainerState
	usage  map[string]ContainerUsage
	calls  int
	fail   bool
}

func (f *statsFake) List(context.Context) ([]ContainerState, error) {
	if f.fail {
		return nil, errors.New("engine down")
	}
	return f.states, nil
}

func (f *statsFake) Stats(_ context.Context, id string) (ContainerUsage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if id == "broken" {
		return ContainerUsage{}, false, errors.New("cgroup gone")
	}
	u, ok := f.usage[id]
	return u, ok, nil
}

func podState(id, ns, pod, ctr string, running bool) ContainerState {
	return ContainerState{ID: id, Running: running, Labels: map[string]string{podNamespaceLabel: ns, podNameLabel: pod, containerLabel: ctr}}
}

func TestResourceMetrics(t *testing.T) {
	at := time.UnixMilli(1_800_000_000_123)
	f := &statsFake{
		states: []ContainerState{
			podState("a", "default", "web", "app", true),
			podState("s", "default", "web", sandboxName, true), // the sandbox: not reported
			podState("b", "kube-system", `we"ird`, "side", true),
			podState("x", "default", "done", "app", false), // not running
			podState("n", "default", "gone", "app", true),  // no figures
			{ID: "other", Running: true},                   // not a pod's
		},
		usage: map[string]ContainerUsage{
			"a": {CPU: 2500 * time.Millisecond, WorkingSet: 1 << 20, Time: at},
			"b": {CPU: time.Second, WorkingSet: 42, Time: at},
		},
	}
	node := func(now time.Time) (NodeUsage, error) {
		return NodeUsage{CPU: 90 * time.Second, WorkingSet: 2 << 30, Time: now}, nil
	}
	var c usageCache
	snap := c.get(context.Background(), f, node, at, t.Logf)
	var b strings.Builder
	if err := writeExposition(&b, snap); err != nil {
		t.Fatal(err)
	}
	want := `# HELP container_cpu_usage_seconds_total [STABLE] Cumulative cpu time consumed by the container in core-seconds
# TYPE container_cpu_usage_seconds_total counter
container_cpu_usage_seconds_total{container="app",namespace="default",pod="web"} 2.5 1800000000123
container_cpu_usage_seconds_total{container="side",namespace="kube-system",pod="we\"ird"} 1 1800000000123
# HELP container_memory_working_set_bytes [STABLE] Current working set of the container in bytes
# TYPE container_memory_working_set_bytes gauge
container_memory_working_set_bytes{container="app",namespace="default",pod="web"} 1048576 1800000000123
container_memory_working_set_bytes{container="side",namespace="kube-system",pod="we\"ird"} 42 1800000000123
# HELP node_cpu_usage_seconds_total [STABLE] Cumulative cpu time consumed by the node in core-seconds
# TYPE node_cpu_usage_seconds_total counter
node_cpu_usage_seconds_total 90 1800000000123
# HELP node_memory_working_set_bytes [STABLE] Current working set of the node in bytes
# TYPE node_memory_working_set_bytes gauge
node_memory_working_set_bytes 2147483648 1800000000123
# HELP scrape_error [ALPHA] 1 if there was an error while getting container metrics, 0 otherwise
# TYPE scrape_error gauge
scrape_error 0
`
	if b.String() != want {
		t.Errorf("exposition:\n%s\nwant:\n%s", b.String(), want)
	}
	// within the TTL the collection is reused; after it, taken again
	calls := f.calls
	c.get(context.Background(), f, node, at.Add(time.Second), t.Logf)
	if f.calls != calls {
		t.Errorf("collected again within the TTL")
	}
	c.get(context.Background(), f, node, at.Add(usageTTL), t.Logf)
	if f.calls == calls {
		t.Errorf("not collected again after the TTL")
	}
}

func TestResourceMetricsErrors(t *testing.T) {
	noNode := func(time.Time) (NodeUsage, error) { return NodeUsage{}, errNoNodeUsage }
	badNode := func(time.Time) (NodeUsage, error) { return NodeUsage{}, fmt.Errorf("no /proc") }
	f := &statsFake{states: []ContainerState{podState("broken", "default", "p", "c", true)}}
	snap := collectUsage(context.Background(), f, noNode, time.Now(), t.Logf)
	if !snap.failed || snap.node != nil || len(snap.containers) != 0 {
		t.Errorf("a broken container: %+v", snap)
	}
	if snap := collectUsage(context.Background(), &statsFake{fail: true}, noNode, time.Now(), t.Logf); !snap.failed {
		t.Error("a failed list is no error")
	}
	if snap := collectUsage(context.Background(), &statsFake{}, badNode, time.Now(), t.Logf); !snap.failed || snap.node != nil {
		t.Errorf("a failed node read: %+v", snap)
	}
	// an engine without stats: the node only, no error
	if snap := collectUsage(context.Background(), newFakeEngine(), noNode, time.Now(), t.Logf); snap.failed || len(snap.containers) != 0 {
		t.Errorf("an engine without stats: %+v", snap)
	}
	var b strings.Builder
	_ = writeExposition(&b, usageSnapshot{failed: true})
	if !strings.HasSuffix(b.String(), "scrape_error 1\n") || strings.Contains(b.String(), "\nnode_cpu_usage_seconds_total ") {
		t.Errorf("exposition:\n%s", b.String())
	}
}

func TestServeResourceMetrics(t *testing.T) {
	f := &statsFake{states: []ContainerState{podState("a", "default", "web", "app", true)},
		usage: map[string]ContainerUsage{"a": {CPU: time.Second, WorkingSet: 7, Time: time.Now()}}}
	a, err := New(nil, f, Options{NodeName: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{header: http.Header{}}
	req, _ := http.NewRequest(http.MethodGet, ResourceMetricsPath, nil)
	a.streamHandler().ServeHTTP(rec, req)
	if rec.code != 200 || !strings.HasPrefix(rec.header.Get("Content-Type"), "text/plain; version=0.0.4") ||
		!strings.Contains(rec.body.String(), `container_memory_working_set_bytes{container="app",namespace="default",pod="web"} 7 `) {
		t.Errorf("%d %v\n%s", rec.code, rec.header, rec.body.String())
	}
}
