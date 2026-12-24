package cmmonitor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// kinds is the alert kinds a JSON receiver got.
func kinds(r *receiver) []Kind {
	var out []Kind
	for _, b := range r.got() {
		var a Alert
		if json.Unmarshal([]byte(b), &a) == nil {
			out = append(out, a.Kind)
		}
	}
	return out
}

func healthOf(c string) *struct {
	Status string `json:"Status"`
} {
	return &struct {
		Status string `json:"Status"`
	}{Status: c}
}

func testConfig(f *fakeEngine) Config {
	return Config{
		Engine: f.sock, DownAfter: 100 * time.Millisecond, PingInterval: 20 * time.Millisecond,
		DiskInterval: 20 * time.Millisecond, RefreshInterval: 20 * time.Millisecond,
		Disk: DiskLimits{MinPercent: 10}, Cooldown: time.Hour, LoopCount: 3, LoopWindow: time.Minute,
		ManualWindow: time.Minute, Root: "/var/lib/sax",
	}
}

func TestMonitorEndToEnd(t *testing.T) {
	f := newFakeEngine(t)
	f.setContainers([]Container{
		{ID: "a1", Names: []string{"/web"}, State: "running", Health: healthOf("healthy")},
		{ID: "b2", Names: []string{"/db"}, State: "running", Status: "Up 1 minute (unhealthy)"},
		{ID: "c3", Names: []string{"/worker"}, State: "restarting"},
	})
	r := newReceiver(t)
	n := NewNotifier([]Webhook{{URL: r.url(), Format: FormatJSON}}, fastDelivery, t.Logf)
	var free atomic.Uint64
	free.Store(50)
	m := New(testConfig(f), Deps{
		Engine: NewSocketEngine(f.sock, ""), Sink: n, Host: "srv1", Logf: t.Logf,
		Stat: func(p string) (DiskUsage, error) { return DiskUsage{Path: p, Free: free.Load(), Total: 100}, nil },
	})
	m.FlushEvery, m.MaxBackoff = 20*time.Millisecond, 50*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	n.Start(ctx)
	go func() { done <- m.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		n.Wait()
	}()

	waitFor(t, "event stream", func() bool { return f.subscribers() == 1 })
	now := time.Now()
	at := func(ms int) int64 { return now.Add(time.Duration(ms) * time.Millisecond).UnixNano() }
	web := Actor{ID: "a1", Attributes: map[string]string{"name": "web", "exitCode": "1"}}
	db := Actor{ID: "b2", Attributes: map[string]string{"name": "db", "exitCode": "137"}}
	f.emit(Event{Type: "container", Action: "kill", Actor: db, TimeNano: at(1)})
	f.emit(Event{Type: "container", Action: "die", Actor: db, TimeNano: at(2)})
	f.emit(Event{Type: "container", Action: "die", Actor: web, TimeNano: at(3)})
	f.emit(Event{Type: "container", Action: "die", Actor: web, TimeNano: at(4)}) // held back
	waitFor(t, "die alert", func() bool { return slices.Contains(kinds(r), KindDie) })

	// /health: db is unhealthy
	h := httptest.NewServer(m.Handler())
	defer h.Close()
	waitFor(t, "container list", func() bool { return len(m.store.get().Containers) == 3 })
	code, body := get(t, h.URL+"/health")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, `"unhealthy":["db"]`) || !strings.Contains(body, `"restarting":["worker"]`) {
		t.Fatalf("health %d %s", code, body)
	}

	// the engine goes away and comes back
	f.setDown(true)
	f.closeStreams()
	waitFor(t, "engine_down", func() bool { return slices.Contains(kinds(r), KindEngineDown) })
	code, body = get(t, h.URL+"/health")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, `"engine":"down"`) {
		t.Fatalf("health %d %s", code, body)
	}
	f.setDown(false)
	waitFor(t, "engine_up", func() bool { return slices.Contains(kinds(r), KindEngineUp) })
	waitFor(t, "event stream again", func() bool { return f.subscribers() >= 1 })
	q := f.allQueries()
	if !slices.ContainsFunc(q, func(s string) bool { return strings.Contains(s, "since=") }) {
		t.Fatalf("reconnect without since: %v", q)
	}

	// disk runs low
	free.Store(5)
	waitFor(t, "disk_low", func() bool { return slices.Contains(kinds(r), KindDiskLow) })
	f.setContainers(nil)
	waitFor(t, "healthy status", func() bool {
		code, _ := get(t, h.URL+"/health")
		return code == http.StatusServiceUnavailable && !health(m.store.get()).hasUnhealthy()
	})
	free.Store(60)
	waitFor(t, "ok status", func() bool { code, _ := get(t, h.URL+"/health"); return code == http.StatusOK })

	_, metrics := get(t, h.URL+"/metrics")
	for _, want := range []string{"sax_engine_up 1", `sax_containers{state="running"} 0`, "sax_monitor_alerts_suppressed_total 1", "sax_disk_low 0"} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %q:\n%s", want, metrics)
		}
	}
	for _, b := range r.got() {
		if strings.Contains(b, `"host":"srv1"`) == false {
			t.Fatalf("alert without host: %s", b)
		}
	}
	if slices.Contains(kinds(r), KindRestartLoop) {
		t.Fatalf("unexpected restart loop: %v", kinds(r))
	}
}

func (b healthBody) hasUnhealthy() bool { return len(b.Containers.Unhealthy) > 0 }

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestMonitorListen(t *testing.T) {
	f := newFakeEngine(t)
	cfg := testConfig(f)
	cfg.Listen = "256.0.0.1:1"
	m := New(cfg, Deps{Engine: NewSocketEngine(f.sock, ""), Sink: NewNotifier(nil, fastDelivery, t.Logf)})
	if err := m.Run(context.Background()); err == nil {
		t.Fatal("bad listen address accepted")
	}
	cfg.Listen = "127.0.0.1:0"
	m = New(cfg, Deps{Engine: NewSocketEngine(f.sock, ""), Sink: NewNotifier(nil, fastDelivery, t.Logf),
		Stat: func(string) (DiskUsage, error) { return DiskUsage{}, errors.New("no disk") }})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := m.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if st := m.store.get(); st.DiskErr != "no disk" || !st.EngineUp {
		t.Fatalf("%+v", st)
	}
}

func TestSocketEngine(t *testing.T) {
	f := newFakeEngine(t)
	e := NewSocketEngine(f.sock, "shop")
	ctx := context.Background()
	if err := e.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	f.setDown(true)
	if err := e.Ping(ctx); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("ping: %v", err)
	}
	f.setContainers([]Container{{ID: "0123456789abcdef"}})
	cs, err := e.Containers(ctx)
	if err != nil || len(cs) != 1 || cs[0].name() != "0123456789ab" {
		t.Fatalf("%+v %v", cs, err)
	}
	if q := f.allQueries(); len(q) != 1 || !strings.Contains(q[0], "com.docker.compose.project%3Dshop") || !strings.Contains(q[0], "all=1") {
		t.Fatalf("query %v", q)
	}
	got := make(chan Event, 1)
	sctx, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() { errc <- e.Events(sctx, time.Unix(5, 7), func(ev Event) { got <- ev }) }()
	waitFor(t, "stream", func() bool { return f.subscribers() == 1 })
	f.emit(Event{Type: "container", Action: "start"})
	if ev := <-got; ev.Action != "start" {
		t.Fatal(ev)
	}
	f.closeStreams()
	if err := <-errc; err == nil {
		t.Fatal("closed stream without error")
	}
	cancel()
	if q := f.allQueries(); !strings.Contains(q[1], "since=5.000000007") || !strings.Contains(q[1], "type") {
		t.Fatalf("events query %v", q)
	}
	bad := NewSocketEngine("/tmp/no-such-sax.sock", "")
	if err := bad.Ping(ctx); err == nil {
		t.Fatal("ping of nothing")
	}
	if _, err := bad.Containers(ctx); err == nil {
		t.Fatal("list of nothing")
	}
}

func TestHealthBody(t *testing.T) {
	st := Status{EngineUp: true, Disk: &DiskUsage{Path: "/x", Free: 5, Total: 100}, DiskLow: true}
	b := health(st)
	if b.Status != "fail" || b.Disk == nil || b.Disk.FreePercent != 5 || !slices.Contains(b.Problems, "disk low") {
		t.Fatalf("%+v", b)
	}
	b = health(Status{EngineUp: true, DiskErr: "boom"})
	if b.Status != "ok" || b.Disk == nil || b.Disk.Error != "boom" {
		t.Fatalf("%+v", b)
	}
	c := Container{ID: "x", Health: healthOf("unhealthy")}
	if !c.unhealthy() || (Container{ID: "y", Health: healthOf("starting"), Status: "(unhealthy)"}).unhealthy() {
		t.Fatal("health precedence")
	}
	var sb strings.Builder
	writeMetrics(&sb, Status{}, Counters{Sent: 2})
	if !strings.Contains(sb.String(), "sax_engine_up 0") || !strings.Contains(sb.String(), "sax_monitor_alerts_sent_total 2") ||
		strings.Contains(sb.String(), "sax_disk_free_bytes") {
		t.Fatal(sb.String())
	}
}
