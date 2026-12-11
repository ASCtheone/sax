package cmm

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
)

func findCtr(f *fakeEngine, name string) *fakeCtr {
	for _, c := range f.containers {
		if c.name == name {
			return c
		}
	}
	return nil
}

func TestRunOneOffDetails(t *testing.T) {
	pollInterval = time.Millisecond
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, `
services:
  web:
    image: x
    environment: {A: base, B: keep}
    deploy: {resources: {limits: {memory: 64M}}, restart_policy: {condition: always}}
    networks: {default: {aliases: [www]}}
    volumes: [data:/data]
volumes: {data: {}}
`)
	var out bytes.Buffer
	f.exitCode["one"] = 0
	if _, err := r.Run(ctx, RunOptions{Service: "web", Name: "one", NoDeps: true, Env: []string{"A=over"}}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.log, "net create demo_default") || !slices.Contains(f.log, "vol create demo_data") {
		t.Fatalf("run --no-deps without networks/volumes: %v", f.log)
	}
	c := findCtr(f, "one")
	cfg, hc := c.opts.Config, c.opts.HostConfig
	if !slices.Contains(cfg.Env, "A=over") || slices.Contains(cfg.Env, "A=base") || !slices.Contains(cfg.Env, "B=keep") {
		t.Fatalf("env = %v", cfg.Env)
	}
	if hc.Memory != 64<<20 || hc.RestartPolicy.Name != container.RestartPolicyDisabled || hc.AutoRemove {
		t.Fatalf("memory %d restart %v autoremove %v", hc.Memory, hc.RestartPolicy, hc.AutoRemove)
	}
	for n, ep := range c.opts.NetworkingConfig.EndpointsConfig {
		if len(ep.Aliases) != 0 {
			t.Fatalf("one-off has aliases on %s: %v", n, ep.Aliases)
		}
	}
	out.Reset()
	if _, err := r.Run(ctx, RunOptions{Service: "web", Name: "two", NoDeps: true, Detach: true, Rm: true}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !findCtr(f, "two").opts.HostConfig.AutoRemove {
		t.Fatal("-d --rm without AutoRemove")
	}
	if got := mergeEnv([]string{"A=1", "B=2"}, []string{"B=3", "C"}); strings.Join(got, ",") != "A=1,B=3,C" {
		t.Fatalf("mergeEnv = %v", got)
	}
}

func TestRunWaitsForDeps(t *testing.T) {
	pollInterval = time.Millisecond
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	f.health["demo-db-1"] = container.Starting
	r, _ := newRunner(t, f, "services:\n  db: {image: x, healthcheck: {test: [CMD, 'true']}}\n  app:\n    image: x\n    depends_on: {db: {condition: service_healthy}}\n")
	f.exitCode["one"] = 0
	go func() {
		time.Sleep(30 * time.Millisecond)
		f.mu.Lock()
		f.health["demo-db-1"] = container.Healthy
		f.mu.Unlock()
	}()
	start := time.Now()
	var out bytes.Buffer
	if _, err := r.Run(ctx, RunOptions{Service: "app", Name: "one"}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("run did not wait for db to be healthy")
	}
}

func TestBuildOncePerImage(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	r, _ := newRunner(t, f, "services:\n  a: {image: shared, build: .}\n  b: {image: shared, build: .}\n  r: {build: 'https://example.com/repo.git'}\n")
	calls := 0
	r.Builder = func(_ context.Context, argv []string) error {
		calls++
		f.images[argv[1]] = true
		return nil
	}
	r.Project, _ = r.Project.WithSelectedServices([]string{"a", "b"})
	if err := r.Up(ctx, UpOptions{}); err != nil || calls != 1 {
		t.Fatalf("shared image built %d times: %v", calls, err)
	}
	p, _ := newRunner(t, f, "services:\n  r: {build: 'https://example.com/repo.git'}\n")
	rs, _ := p.Project.GetService("r")
	if _, _, err := buildArgs(p.Project, rs, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("remote context: %v", err)
	}
}

func TestWaitCancelIsNotTimeout(t *testing.T) {
	pollInterval = time.Millisecond
	f := newFakeEngine()
	f.images["x"] = true
	f.health["demo-db-1"] = container.Starting
	r, _ := newRunner(t, f, "services:\n  db: {image: x, healthcheck: {test: [CMD, 'true']}}\n")
	if err := r.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.waitReady(ctx); err == nil || strings.Contains(err.Error(), "timed out") {
		t.Fatalf("cancel = %v", err)
	}
}
