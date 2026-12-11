package cmm

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func (f *fakeEngine) ContainerAttach(_ context.Context, id string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	f.mu.Lock()
	name := f.containers[id].name
	f.mu.Unlock()
	ours, theirs := net.Pipe()
	go func() {
		frame(theirs, 1, "run "+name+"\n")
		_ = theirs.Close()
	}()
	return client.ContainerAttachResult{HijackedResponse: client.NewHijackedResponse(ours, "")}, nil
}

func (f *fakeEngine) ContainerWait(_ context.Context, id string, _ client.ContainerWaitOptions) client.ContainerWaitResult {
	res, errs := make(chan container.WaitResponse, 1), make(chan error, 1)
	go func() {
		for {
			f.mu.Lock()
			c, ok := f.containers[id]
			var st container.ContainerState
			var code int
			if ok {
				st, code = c.state, f.exitCode[c.name]
			}
			f.mu.Unlock()
			if !ok || st == container.StateExited {
				res <- container.WaitResponse{StatusCode: int64(code)}
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return client.ContainerWaitResult{Result: res, Error: errs}
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	f.health["demo-db-1"] = container.Healthy
	r, _ := newRunner(t, f, "services:\n  db: {image: x, healthcheck: {test: [CMD, 'true']}, ports: ['5432']}\n  app:\n    image: x\n    restart: always\n    ports: ['80']\n    depends_on: {db: {condition: service_healthy}}\n")
	f.exitCode["one"] = 4
	var out bytes.Buffer
	code, err := r.Run(ctx, RunOptions{Service: "app", Name: "one", Cmd: []string{"echo", "hi"}, Rm: true, Env: []string{"E=1"}}, nil, &out, &out)
	if err != nil || code != 4 || out.String() != "run one\n" {
		t.Fatalf("run = %d %v %q", code, err, out.String())
	}
	if !slices.Contains(f.log, "start demo-db-1") || slices.Contains(f.log, "create demo-app-1") {
		t.Fatalf("deps = %v", f.log)
	}
	if !slices.Contains(f.log, "rm one v=true") {
		t.Fatalf("--rm: %v", f.log)
	}
	// detached, no deps, service ports: inspect what was created
	f.log = nil
	out.Reset()
	if _, err := r.Run(ctx, RunOptions{Service: "app", Detach: true, NoDeps: true, ServicePorts: true, Entrypoint: []string{}}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSpace(out.String())
	if !strings.HasPrefix(name, "demo-app-run-") {
		t.Fatalf("name = %q", name)
	}
	for _, c := range f.containers {
		if c.name != name {
			continue
		}
		cfg, hc := c.opts.Config, c.opts.HostConfig
		if cfg.Labels[labelOneoff] != "True" || hc.RestartPolicy.Name != container.RestartPolicyDisabled || len(hc.PortBindings) != 1 || cfg.Entrypoint == nil {
			t.Fatalf("one-off = labels %v restart %v ports %v entrypoint %v", cfg.Labels, hc.RestartPolicy, hc.PortBindings, cfg.Entrypoint)
		}
	}
	f.exitCode["t1"] = 0
	rp, _ := newRunner(t, f, "services:\n  tool: {image: x, profiles: [dev]}\n")
	if code, err := rp.Run(ctx, RunOptions{Service: "tool", Name: "t1"}, nil, &out, &out); err != nil || code != 0 {
		t.Fatalf("run of a profile-disabled service: %d %v", code, err)
	}
	if _, err := r.Run(ctx, RunOptions{Service: "nope"}, nil, &out, &out); err == nil {
		t.Fatal("unknown service")
	}
}

func TestBuild(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	dir := t.TempDir()
	yaml := `
services:
  api:
    build:
      context: ./api
      dockerfile: Dockerfile.dev
      target: dev
      args: {VERSION: "1"}
      labels: {team: core}
      tags: [api:extra]
  inline:
    build: {context: ., dockerfile_inline: "FROM alpine"}
  plain: {image: x}
  bad:
    build: {context: ., ssh: [default]}
`
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(ctx, LoadOptions{WorkingDir: dir, Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	var inline string
	r := &Runner{Engine: f, Project: p, Out: &bytes.Buffer{}, Builder: func(_ context.Context, argv []string) error {
		calls = append(calls, argv)
		for i, a := range argv {
			if a == "-f" && strings.Contains(argv[i+1], "sax-cmm-dockerfile") {
				b, _ := os.ReadFile(argv[i+1])
				inline = string(b)
			}
		}
		f.images[argv[1]] = true
		return nil
	}}
	if err := r.Build(ctx, BuildOptions{Services: []string{"api", "inline", "plain"}, NoCache: true, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	api := strings.Join(calls[0], " ")
	for _, want := range []string{"-t demo-api", "-t api:extra", "-f " + filepath.Join(dir, "api", "Dockerfile.dev"), "--target dev",
		"--build-arg VERSION=1", "--label team=core", "--no-cache", "--progress quiet", filepath.Join(dir, "api")} {
		if !strings.Contains(api, want) {
			t.Errorf("api build %q lacks %q", api, want)
		}
	}
	if len(calls) != 2 || inline != "FROM alpine" {
		t.Fatalf("calls %v inline %q", calls, inline)
	}
	if err := r.Build(ctx, BuildOptions{Services: []string{"bad"}}); err == nil || !strings.Contains(err.Error(), "ssh") {
		t.Fatalf("ssh: %v", err)
	}
	// up builds a missing image; --build rebuilds; --no-build refuses
	r.Project, _ = p.WithSelectedServices([]string{"api"})
	delete(f.images, "demo-api")
	calls = nil
	if err := r.Up(ctx, UpOptions{}); err != nil || len(calls) != 1 {
		t.Fatalf("up builds missing: %d %v", len(calls), err)
	}
	if err := r.Up(ctx, UpOptions{}); err != nil || len(calls) != 1 {
		t.Fatalf("up rebuilt a present image: %d %v", len(calls), err)
	}
	if err := r.Up(ctx, UpOptions{Build: true}); err != nil || len(calls) != 2 {
		t.Fatalf("--build: %d %v", len(calls), err)
	}
	delete(f.images, "demo-api")
	if err := r.Up(ctx, UpOptions{NoBuild: true}); err == nil {
		t.Fatal("--no-build with no image")
	}
	r.Builder = nil
	if err := r.Build(ctx, BuildOptions{Services: []string{"api"}}); err == nil {
		t.Fatal("build without a builder")
	}
}

func TestUpWait(t *testing.T) {
	pollInterval = time.Millisecond
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	f.health["demo-db-1"] = container.Healthy
	f.exitCode["demo-init-1"] = 0
	r, _ := newRunner(t, f, stackYAML)
	if err := r.Up(ctx, UpOptions{Wait: true, WaitTimeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	// the services are up; db then stops being healthy: --wait times out
	if err := r.waitReady(ctx); err != nil {
		t.Fatal(err)
	}
	f.health["demo-db-1"] = container.Starting
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := r.waitReady(tctx); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("wait timeout: %v", err)
	}
	if done, err := conditionMet("c", "ready", &container.State{Status: container.StateExited, ExitCode: 2}); done || err == nil {
		t.Fatal("exited counted as ready")
	}
}
