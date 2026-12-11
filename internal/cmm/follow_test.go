package cmm

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// eventually polls cond for up to 5s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// listErrEngine fails ContainerList while broken is set.
type listErrEngine struct {
	*fakeEngine
	mu     sync.Mutex
	broken bool
}

func (e *listErrEngine) ContainerList(ctx context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	e.mu.Lock()
	b := e.broken
	e.mu.Unlock()
	if b {
		return client.ContainerListResult{}, errors.New("machine down")
	}
	return e.fakeEngine.ContainerList(ctx, o)
}

func TestFollowService(t *testing.T) {
	old := followPoll
	followPoll = 2 * time.Millisecond
	t.Cleanup(func() { followPoll = old })
	f := newFakeEngine()
	f.images["x"] = true
	fakeLogs["demo-web-1"], fakeLogs["demo-web-2"] = "hello 1\n", "hello 2\n"
	r, _ := newRunner(t, f, "services:\n  web: {image: x, scale: 2, ports: ['8080:80', '9090:90/udp']}\n")
	if err := r.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	eng := &listErrEngine{fakeEngine: f}
	r.Engine = eng
	var out syncBuf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var portsMu sync.Mutex
	var portMaps []map[uint16]uint16
	onPorts := func(m map[uint16]uint16) {
		portsMu.Lock()
		portMaps = append(portMaps, m)
		portsMu.Unlock()
	}
	go func() { done <- r.FollowService(ctx, &out, "web", onPorts) }()
	eventually(t, "both replicas' logs", func() bool {
		return strings.Contains(out.String(), "demo-web-1 | hello 1") && strings.Contains(out.String(), "demo-web-2 | hello 2")
	})
	time.Sleep(20 * time.Millisecond) // many polls: the same runs are not streamed again
	portsMu.Lock()
	if len(portMaps) != 1 || len(portMaps[0]) != 1 || portMaps[0][80] != 8080 {
		t.Fatalf("port maps = %v (want one report, 80->8080, no udp)", portMaps)
	}
	portsMu.Unlock()
	if got := out.String(); strings.Count(got, "hello 1") != 1 || strings.Count(got, "http://localhost:8080") != 1 || strings.Contains(got, "9090") {
		t.Fatalf("out = %q", got)
	}

	// replica 1 restarts while 2 runs: only its new run, from its start
	var id1 string
	for id, c := range f.containers {
		if c.name == "demo-web-1" {
			id1 = id
		}
	}
	time.Sleep(time.Millisecond)
	if _, err := f.ContainerRestart(context.Background(), id1, client.ContainerRestartOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "replica 1 again", func() bool { return strings.Count(out.String(), "hello 1") == 2 })
	if strings.Count(out.String(), "hello 2") != 1 {
		t.Fatalf("replica 2 streamed again: %q", out.String())
	}
	f.mu.Lock()
	var sinces []string
	for _, o := range f.logOpts {
		sinces = append(sinces, o.Tail+"/"+o.Since)
	}
	last := f.logOpts[len(f.logOpts)-1]
	f.mu.Unlock()
	if last.Since == "" || last.Tail != "all" || !last.Follow {
		t.Fatalf("restart stream options = %v", sinces)
	}

	// the machine goes away: one retry line, then it carries on
	eng.mu.Lock()
	eng.broken = true
	eng.mu.Unlock()
	eventually(t, "retry line", func() bool { return strings.Contains(out.String(), "machine down (retrying)") })
	time.Sleep(10 * time.Millisecond)
	if strings.Count(out.String(), "retrying") != 1 {
		t.Fatalf("retry spam: %q", out.String())
	}
	f.mu.Lock()
	for _, c := range f.containers {
		c.state = container.StateExited
	}
	f.mu.Unlock()
	eng.mu.Lock()
	eng.broken = false
	eng.mu.Unlock()
	eventually(t, "waiting line", func() bool { return strings.Contains(out.String(), "waiting for it") })
	eventually(t, "ports withdrawn", func() bool {
		portsMu.Lock()
		defer portsMu.Unlock()
		return len(portMaps) >= 2 && len(portMaps[len(portMaps)-1]) == 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := r.FollowService(context.Background(), &out, "nope", nil); err == nil {
		t.Fatal("unknown service")
	}
}

func TestReportPortsFilters(t *testing.T) {
	var got []map[uint16]uint16
	f := &follower{onPorts: func(m map[uint16]uint16) { got = append(got, m) }}
	f.reportPorts(nil) // nothing yet, nothing to withdraw
	cs := []container.Summary{{State: container.StateRunning, Ports: []container.PortSummary{
		{PrivatePort: 80, PublicPort: 8080, Type: "TCP", IP: netip.MustParseAddr("0.0.0.0")},
		{PrivatePort: 81, PublicPort: 8081, Type: "tcp", IP: netip.MustParseAddr("192.168.1.5")}, // not on loopback
		{PrivatePort: 82, PublicPort: 8082, Type: "tcp", IP: netip.MustParseAddr("127.0.0.1")},
		{PrivatePort: 53, PublicPort: 5353, Type: "udp"},
	}}}
	f.reportPorts(cs)
	f.reportPorts(cs) // unchanged: not reported again
	f.reportPorts(nil)
	if len(got) != 2 || len(got[0]) != 2 || got[0][80] != 8080 || got[0][82] != 8082 || len(got[1]) != 0 {
		t.Fatalf("reports = %v", got)
	}
}
