package cmmonitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asc/sax/internal/kctl"
)

var kubeNow = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// ev is a watch event of an object given as JSON.
func kev(t *testing.T, typ, obj string) kctl.Event {
	t.Helper()
	var o kctl.Object
	if err := json.Unmarshal([]byte(obj), &o); err != nil {
		t.Fatal(err)
	}
	return kctl.Event{Type: typ, Object: o}
}

func titles(as []Alert) []string {
	var out []string
	for _, a := range as {
		out = append(out, string(a.Kind)+": "+a.Title)
	}
	return out
}

const (
	nodeReady    = `{"kind":"Node","metadata":{"name":"n2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	nodeNotReady = `{"kind":"Node","metadata":{"name":"n2"},"status":{"conditions":[{"type":"Ready","status":"Unknown","reason":"NodeStatusUnknown","message":"stopped posting"}]}}`
)

func TestKubeTrackerNodes(t *testing.T) {
	tr := newKubeTracker(5 * time.Minute)
	steps := []struct {
		typ, obj string
		want     []string
	}{
		{"ADDED", nodeReady, nil},
		{"MODIFIED", nodeNotReady, []string{"node_not_ready: node n2 is NotReady"}},
		{"MODIFIED", nodeNotReady, nil}, // still NotReady: once
		{"MODIFIED", nodeReady, []string{"node_ready: node n2 is Ready again"}},
		{"MODIFIED", nodeReady, nil},
		{"MODIFIED", nodeNotReady, []string{"node_not_ready: node n2 is NotReady"}},
		{"DELETED", nodeNotReady, nil},
		{"ADDED", nodeReady, nil}, // a new node of that name owes no recovery
		{"ADDED", `{"kind":"Node","metadata":{"name":"n9"},"status":{"conditions":5}}`, nil},
	}
	for i, s := range steps {
		got := titles(tr.node(kev(t, s.typ, s.obj), kubeNow))
		if !slices.Equal(got, s.want) {
			t.Errorf("step %d: %v, want %v", i, got, s.want)
		}
	}
	a := tr.node(kev(t, "MODIFIED", nodeNotReady), kubeNow)[0]
	if a.Severity != SevCritical || a.Object != "node/n2" || a.Text != "node/n2: NodeStatusUnknown: stopped posting" {
		t.Errorf("alert %+v", a)
	}
}

func podJSON(phase, status string) string {
	return fmt.Sprintf(`{"kind":"Pod","metadata":{"name":"web-1","namespace":"shop","creationTimestamp":"2026-12-30T11:58:00Z"},
		"status":{"phase":%q,"containerStatuses":[%s]}}`, phase, status)
}

const (
	crashing = `{"name":"web","restartCount":4,"state":{"waiting":{"reason":"CrashLoopBackOff","message":"back-off"}}}`
	running  = `{"name":"web","ready":true,"state":{"running":{}}}`
	oomAt1   = `{"name":"web","state":{"running":{}},"lastTerminationState":{"terminated":{"exitCode":137,"reason":"OOMKilled","finishedAt":"2026-12-30T11:59:00Z"}}}`
	oomAt2   = `{"name":"web","state":{"running":{}},"lastTerminationState":{"terminated":{"exitCode":137,"reason":"OOMKilled","finishedAt":"2026-12-30T11:59:30Z"}}}`
)

func TestKubeTrackerPods(t *testing.T) {
	tr := newKubeTracker(5 * time.Minute)
	steps := []struct {
		typ, obj string
		want     []string
	}{
		{"ADDED", podJSON("Running", running), nil},
		{"MODIFIED", podJSON("Running", crashing), []string{"crash_loop: pod shop/web-1: web is in CrashLoopBackOff"}},
		{"MODIFIED", podJSON("Running", crashing), nil},
		{"MODIFIED", podJSON("Running", running), nil},
		{"MODIFIED", podJSON("Running", crashing), []string{"crash_loop: pod shop/web-1: web is in CrashLoopBackOff"}},
		{"MODIFIED", podJSON("Running", oomAt1), []string{"pod_oom: pod shop/web-1: web was killed for memory"}},
		{"MODIFIED", podJSON("Running", oomAt1), nil},
		{"MODIFIED", podJSON("Running", oomAt2), []string{"pod_oom: pod shop/web-1: web was killed for memory"}},
		{"DELETED", podJSON("Running", oomAt2), nil},
		{"ADDED", podJSON("Running", oomAt2), []string{"pod_oom: pod shop/web-1: web was killed for memory"}},
		{"ADDED", `{"kind":"Pod","metadata":{"name":"p"},"status":5}`, nil},
	}
	for i, s := range steps {
		got := titles(tr.pod(kev(t, s.typ, s.obj), kubeNow))
		if !slices.Equal(got, s.want) {
			t.Errorf("step %d: %v, want %v", i, got, s.want)
		}
	}
}

func TestKubeTrackerPending(t *testing.T) {
	tr := newKubeTracker(5 * time.Minute)
	pending := `{"kind":"Pod","metadata":{"name":"db-0","namespace":"shop","creationTimestamp":"2026-12-30T11:58:00Z"},
		"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes fit"}]}}`
	if got := tr.pod(kev(t, "ADDED", pending), kubeNow); len(got) != 0 {
		t.Fatalf("young pending pod alerted: %v", titles(got))
	}
	if got := tr.tick(kubeNow.Add(2 * time.Minute)); len(got) != 0 {
		t.Fatalf("at 4m: %v", titles(got))
	}
	got := tr.tick(kubeNow.Add(4 * time.Minute))
	if len(got) != 1 || got[0].Kind != KindPodPending || got[0].Severity != SevWarning || !strings.Contains(got[0].Text, "Unschedulable") {
		t.Fatalf("at 6m: %+v", got)
	}
	if got := tr.tick(kubeNow.Add(5 * time.Minute)); len(got) != 0 {
		t.Fatalf("alerted twice: %v", titles(got))
	}
	running := strings.Replace(pending, `"phase":"Pending"`, `"phase":"Running"`, 1)
	tr.pod(kev(t, "MODIFIED", running), kubeNow.Add(6*time.Minute))
	if len(tr.pending) != 0 || len(tr.active) != 0 {
		t.Fatalf("running pod still tracked: %v %v", tr.pending, tr.active)
	}
}

func TestKubeTrackerJobs(t *testing.T) {
	tr := newKubeTracker(time.Minute)
	failed := `{"kind":"Job","metadata":{"name":"backup","namespace":"ops"},"status":{"conditions":[{"type":"Failed","status":"True","reason":"BackoffLimitExceeded"}]}}`
	running := `{"kind":"Job","metadata":{"name":"backup","namespace":"ops"},"status":{"active":1}}`
	steps := []struct {
		typ, obj string
		want     []string
	}{
		{"ADDED", running, nil},
		{"MODIFIED", failed, []string{"job_failed: job ops/backup failed"}},
		{"MODIFIED", failed, nil},
		{"DELETED", failed, nil},
		{"ADDED", failed, []string{"job_failed: job ops/backup failed"}},
		{"ADDED", `{"kind":"Job","metadata":{"name":"j"},"status":[]}`, nil},
	}
	for i, s := range steps {
		if got := titles(tr.job(kev(t, s.typ, s.obj), kubeNow)); !slices.Equal(got, s.want) {
			t.Errorf("step %d: %v, want %v", i, got, s.want)
		}
	}
	if got := problemText(kctl.Problem{Object: "job/a/b"}); got != "job/a/b" {
		t.Errorf("bare text %q", got)
	}
}

func TestResolveKubeconfig(t *testing.T) {
	has := func(set ...string) func(string) bool { return func(p string) bool { return slices.Contains(set, p) } }
	cases := []struct {
		spec, home string
		exists     func(string) bool
		want       string
	}{
		{"off", "/h", has(), ""},
		{"", "/h", has(), ""},
		{"/etc/k.conf", "/h", has(), "/etc/k.conf"},
		{"auto", "/h", has(), ""},
		{"auto", "/h", has("/h/.sax/k/admin.kubeconfig"), "/h/.sax/k/admin.kubeconfig"},
		{"auto", "/h", has("/var/lib/sax/k/admin.kubeconfig", "/h/.sax/k/admin.kubeconfig"), "/var/lib/sax/k/admin.kubeconfig"},
		{"auto", "", has("/h/.sax/k/admin.kubeconfig"), ""},
	}
	for _, c := range cases {
		if got := ResolveKubeconfig(c.spec, c.home, c.exists); got != c.want {
			t.Errorf("%q in %q: %q, want %q", c.spec, c.home, got, c.want)
		}
	}
}

// fakeCluster answers watches from per-resource event lists, then ends
// the stream (or fails it) so the monitor reconnects.
type fakeCluster struct {
	mu     sync.Mutex
	events map[string][]string
	calls  map[string]int
	scopes map[string]kctl.Selector
	t      *testing.T
}

func (f *fakeCluster) Watch(ctx context.Context, resource string, s kctl.Selector, fn func(kctl.Event)) error {
	f.mu.Lock()
	f.calls[resource]++
	f.scopes[resource] = s
	n := f.calls[resource]
	evs := f.events[resource]
	f.mu.Unlock()
	if n > 2 { // after a reconnect: stay connected
		<-ctx.Done()
		return ctx.Err()
	}
	for _, e := range evs {
		fn(kev(f.t, "ADDED", e))
	}
	if n == 1 {
		return errors.New("stream reset")
	}
	return nil
}

func TestMonitorWatchesCluster(t *testing.T) {
	pending := `{"kind":"Pod","metadata":{"name":"db-0","namespace":"shop","creationTimestamp":"2026-12-30T10:00:00Z"},"status":{"phase":"Pending"}}`
	fc := &fakeCluster{t: t, calls: map[string]int{}, scopes: map[string]kctl.Selector{}, events: map[string][]string{
		"nodes": {nodeNotReady},
		"pods":  {podJSON("Running", crashing), pending},
		"jobs":  {`{"kind":"Job","metadata":{"name":"j","namespace":"ops"},"status":{"conditions":[{"type":"Failed","status":"True"}]}}`},
	}}
	sink := &memSink{}
	m := New(Config{Cooldown: time.Hour, PendingAfter: time.Minute}, Deps{Sink: sink, Cluster: fc, Logf: t.Logf,
		Now: func() time.Time { return kubeNow }})
	m.FlushEvery, m.MaxBackoff, m.PendingCheckEvery = 20*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		go m.dispatch(ctx)
		m.watchCluster(ctx)
		close(done)
	}()
	waitFor(t, "four alerts", func() bool { return len(sink.kinds()) >= 4 })
	waitFor(t, "reconnects", func() bool {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		return fc.calls["nodes"] >= 3 && fc.calls["pods"] >= 3 && fc.calls["jobs"] >= 3
	})
	cancel()
	<-done
	got := sink.kinds()
	slices.Sort(got)
	want := []Kind{KindCrashLoop, KindJobFailed, KindNodeNotReady, KindPodPending}
	if !slices.Equal(got, want) {
		t.Errorf("alerts %v, want %v (once each across reconnects)", got, want)
	}
	if !fc.scopes["pods"].AllNamespaces || fc.scopes["nodes"].AllNamespaces {
		t.Errorf("scopes %+v", fc.scopes)
	}
	// without a cluster the loop returns at once
	New(Config{}, Deps{Sink: sink}).watchCluster(context.Background())
}

// memSink keeps the alerts it gets.
type memSink struct {
	mu     sync.Mutex
	alerts []Alert
}

func (s *memSink) Notify(a Alert) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = append(s.alerts, a)
}

func (s *memSink) Counts() (int64, int64, int64) { return 0, 0, 0 }

func (s *memSink) kinds() []Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Kind
	for _, a := range s.alerts {
		out = append(out, a.Kind)
	}
	return out
}

func TestAlertKeyWithObject(t *testing.T) {
	a := Alert{Kind: KindCrashLoop, Object: "pod/a/b", Container: "c"}
	b := Alert{Kind: KindCrashLoop, Object: "pod/a/x", Container: "c"}
	if a.key() == b.key() {
		t.Error("two pods share a rate limit key")
	}
	for k, want := range map[Kind]Severity{KindNodeReady: SevResolved, KindPodPending: SevWarning, KindPodOOM: SevCritical} {
		if got := severityOf(k); got != want {
			t.Errorf("%s: %s, want %s", k, got, want)
		}
	}
}
