package cmm

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/container"
)

const rolloutYAML = `

services:
  web:
    image: web:1
    ports: ["8080:80"]
  worker:
    image: worker:1
  db:
    image: postgres:17
    volumes: [pg:/var/lib/postgresql/data]
volumes:
  pg: {}
`

// rolloutRunner brings rolloutYAML up, then changes the services named
// (a new environment variable makes them stale).
func rolloutRunner(t *testing.T, f *fakeEngine, yaml string, change ...string) *Runner {
	t.Helper()
	pollInterval = time.Millisecond
	r, out := newRunner(t, f, yaml)
	r.Ports = f
	if err := r.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	for _, name := range change {
		s, err := r.Project.GetService(name)
		if err != nil {
			t.Fatal(err)
		}
		s.Environment = types.NewMappingWithEquals([]string{"VERSION=2"})
		r.Project.Services[name] = s
	}
	f.log = nil
	return r
}

func rolloutOpts() UpOptions {
	return UpOptions{Rollout: true, RolloutTimeout: 2 * time.Second, MinReady: 5 * time.Millisecond}
}

func at(log []string, s string) int { return slices.Index(log, s) }

func TestRolloutStartsFirstAndTakesOverPorts(t *testing.T) {
	f := newFakeEngine()
	f.health["demo-web-1-rollout"] = container.Healthy
	r := rolloutRunner(t, f, rolloutYAML, "web")
	if err := r.Up(context.Background(), rolloutOpts()); err != nil {
		t.Fatalf("rollout: %v\n%v", err, f.log)
	}
	want := []string{"create demo-web-1-rollout", "start demo-web-1-rollout", "takeover demo-web-1-rollout from demo-web-1",
		"stop demo-web-1", "rm demo-web-1 v=false", "rename demo-web-1-rollout demo-web-1"}
	last := -1
	for _, w := range want {
		i := at(f.log, w)
		if i <= last {
			t.Fatalf("%q missing or out of order in %v", w, f.log)
		}
		last = i
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.lookupLocked("demo-web-1")
	if c == nil || c.state != container.StateRunning || len(c.opts.HostConfig.PortBindings) != 1 {
		t.Fatalf("after the rollout: %+v", c)
	}
	if slices.ContainsFunc(f.log, func(s string) bool { return strings.Contains(s, "worker") || strings.Contains(s, "db") }) {
		t.Fatalf("unchanged services touched: %v", f.log)
	}
}

func TestRolloutWithoutPortsSkipsTheTakeover(t *testing.T) {
	f := newFakeEngine()
	r := rolloutRunner(t, f, rolloutYAML, "worker")
	if err := r.Up(context.Background(), rolloutOpts()); err != nil {
		t.Fatal(err)
	}
	if at(f.log, "start demo-worker-1-rollout") > at(f.log, "stop demo-worker-1") || at(f.log, "rename demo-worker-1-rollout demo-worker-1") < 0 {
		t.Fatalf("not start-first: %v", f.log)
	}
	if slices.ContainsFunc(f.log, func(s string) bool { return strings.HasPrefix(s, "takeover") }) {
		t.Fatalf("took over ports of a service without any: %v", f.log)
	}
}

func TestRolloutFailureKeepsTheOldContainer(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fakeEngine)
		want  string
	}{
		{"unhealthy", func(f *fakeEngine) { f.health["demo-web-1-rollout"] = container.Unhealthy }, "unhealthy"},
		{"exits", func(f *fakeEngine) { f.exitCode["demo-web-1-rollout"] = 1 }, "stopped"},
		{"never healthy", func(f *fakeEngine) { f.health["demo-web-1-rollout"] = container.Starting }, "within"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			tc.setup(f)
			r := rolloutRunner(t, f, rolloutYAML, "web")
			o := rolloutOpts()
			o.RolloutTimeout = 50 * time.Millisecond
			err := r.Up(context.Background(), o)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "keeps serving") {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if c := f.lookupLocked("demo-web-1"); c == nil || c.state != container.StateRunning || len(c.opts.HostConfig.PortBindings) != 1 {
				t.Fatalf("old container after a failed rollout: %+v", c)
			}
			if f.lookupLocked("demo-web-1-rollout") != nil {
				t.Fatalf("the failed new container was left: %v", f.log)
			}
		})
	}
}

func TestRolloutStopFirstCases(t *testing.T) {
	cases := []struct {
		name, yaml, service, why string
	}{
		{"writes a volume", rolloutYAML, "db", "writes to volume pg"},
		{"order stop-first", strings.Replace(rolloutYAML, "    image: worker:1\n", "    image: worker:1\n    deploy: {update_config: {order: stop-first}}\n", 1), "worker", "stop-first"},
		{"joined by another", strings.Replace(rolloutYAML, "    image: worker:1\n", "    image: worker:1\n    network_mode: service:web\n", 1), "web", "joins its network"},
		{"ports changed", rolloutYAML, "web", "published ports changed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeEngine()
			r := rolloutRunner(t, f, tc.yaml, tc.service)
			if tc.name == "ports changed" {
				s, _ := r.Project.GetService("web")
				s.Ports[0].Published = "9090"
				r.Project.Services["web"] = s
			}
			var out strings.Builder
			r.Out = &out
			if err := r.Up(context.Background(), rolloutOpts()); err != nil {
				t.Fatalf("up: %v\n%s", err, out.String())
			}
			name := "demo-" + tc.service + "-1"
			if at(f.log, "stop "+name) > at(f.log, "create "+name) || at(f.log, "create "+name) < 0 {
				t.Fatalf("not stop-first: %v", f.log)
			}
			if !strings.Contains(out.String(), tc.why) {
				t.Fatalf("output %q does not say %q", out.String(), tc.why)
			}
		})
	}
}

func TestRolloutAllowsStartFirstVolumes(t *testing.T) {
	f := newFakeEngine()
	yaml := strings.Replace(rolloutYAML, "    volumes: [pg:/var/lib/postgresql/data]\n",
		"    volumes: [pg:/var/lib/postgresql/data]\n    deploy: {update_config: {order: start-first}}\n", 1)
	r := rolloutRunner(t, f, yaml, "db")
	if err := r.Up(context.Background(), rolloutOpts()); err != nil {
		t.Fatal(err)
	}
	if at(f.log, "create demo-db-1-rollout") < 0 {
		t.Fatalf("start-first was not honoured: %v", f.log)
	}
}

func TestRolloutRemovesALeftover(t *testing.T) {
	f := newFakeEngine()
	f.health["demo-web-1-rollout"] = container.Healthy
	r := rolloutRunner(t, f, rolloutYAML, "web")
	s, _ := r.Project.GetService("web")
	opts, err := createOptions(r.Project, s, 1, "x", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	opts.Name = "demo-web-1-rollout"
	opts.Config.Labels = map[string]string{} // not a project container: an interrupted rollout's
	if _, err := f.ContainerCreate(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if err := r.Up(context.Background(), rolloutOpts()); err != nil {
		t.Fatalf("rollout over a leftover: %v\n%v", err, f.log)
	}
	if at(f.log, "rm demo-web-1-rollout v=false") < 0 {
		t.Fatalf("leftover not removed: %v", f.log)
	}
}

func TestRolloutNeedsTakeoverForPorts(t *testing.T) {
	f := newFakeEngine()
	r := rolloutRunner(t, f, rolloutYAML, "web")
	r.Ports = nil
	err := r.Up(context.Background(), rolloutOpts())
	if err == nil || !strings.Contains(err.Error(), "port takeover") {
		t.Fatalf("err %v", err)
	}
}

func TestRolloutStoppedContainerIsRecreated(t *testing.T) {
	f := newFakeEngine()
	r := rolloutRunner(t, f, rolloutYAML, "web")
	f.mu.Lock()
	f.lookupLocked("demo-web-1").state = container.StateExited
	f.mu.Unlock()
	if err := r.Up(context.Background(), rolloutOpts()); err != nil {
		t.Fatal(err)
	}
	if at(f.log, "create demo-web-1") < 0 || at(f.log, "create demo-web-1-rollout") >= 0 {
		t.Fatalf("a stopped container must be recreated plainly: %v", f.log)
	}
}

func TestSamePorts(t *testing.T) {
	f := newFakeEngine()
	r := rolloutRunner(t, f, rolloutYAML)
	s, _ := r.Project.GetService("web")
	a, _ := createOptions(r.Project, s, 1, "x", "", nil)
	b, _ := createOptions(r.Project, s, 1, "y", "", nil)
	if !samePorts(a.HostConfig, b.HostConfig) {
		t.Fatal("same service, different ports")
	}
	if samePorts(a.HostConfig, nil) || !samePorts(nil, nil) {
		t.Fatal("nil handling")
	}
	c := *b.HostConfig
	c.PublishAllPorts = true
	if samePorts(a.HostConfig, &c) {
		t.Fatal("-P ignored")
	}
}
