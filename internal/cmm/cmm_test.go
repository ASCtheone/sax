package cmm

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

func loadYAML(t *testing.T, yaml string, o LoadOptions) *types.Project {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	o.WorkingDir, o.Name = dir, "demo"
	p, err := Load(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const richYAML = `
services:
  web:
    image: nginx:1
    command: ["nginx", "-g", "daemon off;"]
    environment: {A: "1", EMPTY: ""}
    ports: ["127.0.0.1:8080:80", "53/udp"]
    expose: ["9000"]
    volumes: [data:/data:ro, ./site:/site, {type: tmpfs, target: /tmp, tmpfs: {size: 1048576}}]
    networks:
      front: {aliases: [www], priority: 10}
      back: {}
    restart: on-failure:3
    healthcheck: {test: ["CMD", "true"], interval: 2s, retries: 4}
    stop_grace_period: 20s
    labels: {team: web}
    extra_hosts: ["db.local:10.0.0.5"]
    deploy: {resources: {limits: {memory: 128m, cpus: "0.5"}}}
    ulimits: {nofile: {soft: 100, hard: 200}, nproc: 50}
    secrets: [token]
    configs: [{source: conf, target: /etc/app.conf}]
    tmpfs: ["/run:size=1m"]
  db:
    image: redis:7
    network_mode: "service:web"
    healthcheck: {disable: true}
volumes:
  data: {}
networks:
  front: {}
  back: {}
secrets:
  token: {file: ./token.txt}
configs:
  conf: {file: ./app.conf}
`

func TestCreateOptions(t *testing.T) {
	p := loadYAML(t, richYAML, LoadOptions{})
	web, _ := p.GetService("web")
	o, err := createOptions(p, web, 1, "h1", "sha256:img", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, hc := o.Config, o.HostConfig
	if o.Name != "demo-web-1" || c.Labels[labelProject] != "demo" || c.Labels[labelService] != "web" ||
		c.Labels[labelNumber] != "1" || c.Labels[labelConfigHash] != "h1" || c.Labels["team"] != "web" || c.Labels[labelOneoff] != "False" {
		t.Fatalf("name/labels = %s %v", o.Name, c.Labels)
	}
	if !slices.Equal(c.Env, []string{"A=1", "EMPTY="}) || !slices.Equal(c.Cmd, []string{"nginx", "-g", "daemon off;"}) {
		t.Fatalf("env/cmd = %v %v", c.Env, c.Cmd)
	}
	for _, p := range []string{"80/tcp", "53/udp", "9000/tcp"} {
		if _, ok := c.ExposedPorts[network.MustParsePort(p)]; !ok {
			t.Errorf("exposed %s missing: %v", p, c.ExposedPorts)
		}
	}
	if b := hc.PortBindings[network.MustParsePort("80/tcp")]; len(b) != 1 || b[0].HostPort != "8080" || b[0].HostIP.String() != "127.0.0.1" {
		t.Fatalf("bindings = %v", hc.PortBindings)
	}
	if c.Healthcheck == nil || c.Healthcheck.Interval != 2*time.Second || c.Healthcheck.Retries != 4 || c.StopTimeout == nil || *c.StopTimeout != 20 {
		t.Fatalf("health/stop = %+v %v", c.Healthcheck, c.StopTimeout)
	}
	if hc.RestartPolicy.Name != container.RestartPolicyOnFailure || hc.RestartPolicy.MaximumRetryCount != 3 {
		t.Fatalf("restart = %+v", hc.RestartPolicy)
	}
	if hc.Memory != 128<<20 || hc.NanoCPUs != 5e8 || len(hc.Ulimits) != 2 || !slices.Equal(hc.ExtraHosts, []string{"db.local:10.0.0.5"}) || hc.Tmpfs["/run"] != "size=1m" {
		t.Fatalf("resources = mem %d cpu %d ulimits %v hosts %v tmpfs %v", hc.Memory, hc.NanoCPUs, hc.Ulimits, hc.ExtraHosts, hc.Tmpfs)
	}
	targets := map[string]mount.Mount{}
	for _, m := range hc.Mounts {
		targets[m.Target] = m
	}
	if m := targets["/data"]; m.Source != "demo_data" || !m.ReadOnly || m.Type != mount.TypeVolume {
		t.Errorf("volume mount = %+v", m)
	}
	if len(hc.Binds) != 1 || !strings.HasSuffix(hc.Binds[0], "/site:/site") || !filepath.IsAbs(hc.Binds[0]) {
		t.Errorf("short-syntax bind = %v (want HostConfig.Binds, which creates the path)", hc.Binds)
	}
	if c.Labels[labelImage] != "sha256:img" {
		t.Errorf("image label = %q", c.Labels[labelImage])
	}
	if m := targets["/tmp"]; m.Type != mount.TypeTmpfs || m.TmpfsOptions == nil || m.TmpfsOptions.SizeBytes != 1<<20 {
		t.Errorf("tmpfs mount = %+v", m)
	}
	if m := targets["/run/secrets/token"]; !m.ReadOnly || !strings.HasSuffix(m.Source, "token.txt") {
		t.Errorf("secret mount = %+v", m)
	}
	if m := targets["/etc/app.conf"]; !m.ReadOnly || !strings.HasSuffix(m.Source, "app.conf") {
		t.Errorf("config mount = %+v", m)
	}
	if hc.NetworkMode != "demo_front" || len(o.NetworkingConfig.EndpointsConfig) != 2 {
		t.Fatalf("network = %s %v", hc.NetworkMode, o.NetworkingConfig.EndpointsConfig)
	}
	if ep := o.NetworkingConfig.EndpointsConfig["demo_front"]; !slices.Equal(ep.Aliases, []string{"web", "www"}) {
		t.Fatalf("aliases = %v", ep.Aliases)
	}

	db, _ := p.GetService("db")
	o, err = createOptions(p, db, 1, "h2", "", func(svc string) (string, error) { return "id-of-" + svc, nil })
	if err != nil {
		t.Fatal(err)
	}
	if o.HostConfig.NetworkMode != "container:id-of-web" || o.NetworkingConfig != nil || o.Config.Healthcheck.Test[0] != "NONE" {
		t.Fatalf("db = %s %+v %+v", o.HostConfig.NetworkMode, o.NetworkingConfig, o.Config.Healthcheck)
	}
}

func TestRestartPolicy(t *testing.T) {
	max := uint64(2)
	tests := []struct {
		s    types.ServiceConfig
		want string
		n    int
		bad  bool
	}{
		{types.ServiceConfig{}, "no", 0, false},
		{types.ServiceConfig{Restart: "always"}, "always", 0, false},
		{types.ServiceConfig{Restart: "unless-stopped"}, "unless-stopped", 0, false},
		{types.ServiceConfig{Restart: "on-failure:5"}, "on-failure", 5, false},
		{types.ServiceConfig{Restart: "on-failure:x"}, "", 0, true},
		{types.ServiceConfig{Restart: "sometimes"}, "", 0, true},
		{types.ServiceConfig{Deploy: &types.DeployConfig{RestartPolicy: &types.RestartPolicy{Condition: "on-failure", MaxAttempts: &max}}}, "on-failure", 2, false},
		{types.ServiceConfig{Deploy: &types.DeployConfig{RestartPolicy: &types.RestartPolicy{Condition: "any"}}}, "always", 0, false},
		{types.ServiceConfig{Deploy: &types.DeployConfig{RestartPolicy: &types.RestartPolicy{Condition: "none"}}}, "no", 0, false},
	}
	for _, tt := range tests {
		rp, err := restartPolicy(tt.s)
		if (err != nil) != tt.bad || (!tt.bad && (string(rp.Name) != tt.want || rp.MaximumRetryCount != tt.n)) {
			t.Errorf("%+v: %+v %v", tt.s.Restart, rp, err)
		}
	}
}

func TestLoadProfilesAndUnsupported(t *testing.T) {
	p := loadYAML(t, "services:\n  a: {image: x}\n  b: {image: y, profiles: [dev]}\n", LoadOptions{})
	if !slices.Equal(p.ServiceNames(), []string{"a"}) {
		t.Fatalf("services = %v", p.ServiceNames())
	}
	p = loadYAML(t, "services:\n  a: {image: x}\n  b: {image: y, profiles: [dev]}\n", LoadOptions{Profiles: []string{"dev"}})
	if len(p.ServiceNames()) != 2 {
		t.Fatalf("with profile = %v", p.ServiceNames())
	}
	dir := t.TempDir()
	bad := "services:\n  a: {image: x, deploy: {mode: global}}\nnetworks:\n  o: {driver: overlay}\nsecrets:\n  s: {environment: TOKEN}\n" +
		"configs:\n  c: {content: hi}\n"
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(bad+"  # end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2 := &types.Project{Name: "x", Services: types.Services{"a": {Name: "a", Deploy: &types.DeployConfig{Mode: "global"},
		ContainerSpec: types.ContainerSpec{Secrets: []types.ServiceSecretConfig{{Source: "s"}}, Configs: []types.ServiceConfigObjConfig{{Source: "c"}}}}},
		Networks: types.Networks{"o": {Driver: "overlay"}}, Secrets: types.Secrets{"s": {Environment: "TOKEN"}}, Configs: types.Configs{"c": {Content: "hi"}}}
	err := checkSupported(p2)
	for _, want := range []string{"deploy.mode: global", "networks.o.driver: overlay", "secrets.s", "configs.c"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

const stackYAML = `
services:
  init:
    image: alpine
    command: "true"
  db:
    image: redis
    healthcheck: {test: ["CMD", "ping"]}
  app:
    image: alpine
    depends_on:
      init: {condition: service_completed_successfully}
      db: {condition: service_healthy}
    deploy: {replicas: 2}
    volumes: [data:/data]
volumes:
  data: {}
`

func newRunner(t *testing.T, f *fakeEngine, yaml string) (*Runner, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	return &Runner{Engine: f, Project: loadYAML(t, yaml, LoadOptions{}), Out: &out}, &out
}

func TestUpDown(t *testing.T) {
	pollInterval = time.Millisecond
	f := newFakeEngine()
	f.health["demo-db-1"] = container.Healthy
	f.exitCode["demo-init-1"] = 0
	r, out := newRunner(t, f, stackYAML)
	ctx := context.Background()
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	if f.networks["demo_default"] == nil || f.volumes["demo_data"] == nil || len(f.containers) != 4 || !slices.Contains(f.pulled, "redis") {
		t.Fatalf("after up: nets %v vols %v ctrs %d pulled %v", f.networks, f.volumes, len(f.containers), f.pulled)
	}
	idx := func(s string) int { return slices.Index(f.log, s) }
	if idx("start demo-app-1") < idx("start demo-db-1") || idx("start demo-app-1") < idx("start demo-init-1") {
		t.Fatalf("order: %v", f.log)
	}
	f.log = nil
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(f.log, func(s string) bool { return strings.HasPrefix(s, "create") }) {
		t.Fatalf("second up recreated: %v", f.log)
	}
	// a changed service is recreated; scaling down removes the extra replica
	r.Project = loadYAML(t, strings.Replace(stackYAML, "replicas: 2", "replicas: 1", 1), LoadOptions{})
	app, _ := r.Project.GetService("app")
	app.Environment = types.NewMappingWithEquals([]string{"X=1"})
	r.Project.Services["app"] = app
	f.log = nil
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.log, "rm demo-app-2 v=false") || !slices.Contains(f.log, "create demo-app-1") {
		t.Fatalf("recreate/scale: %v", f.log)
	}
	// an orphan is reported, then removed with --remove-orphans
	delete(r.Project.Services, "init")
	app, _ = r.Project.GetService("app")
	delete(app.DependsOn, "init")
	r.Project.Services["app"] = app
	out.Reset()
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Found orphan container (demo-init-1)") {
		t.Fatalf("orphan warning: %s", out)
	}
	if err := r.Down(ctx, DownOptions{Volumes: true, RemoveOrphans: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.containers) != 0 || len(f.networks) != 0 || len(f.volumes) != 0 {
		t.Fatalf("after down: %d %v %v", len(f.containers), f.networks, f.volumes)
	}
}

func TestDependencyFailures(t *testing.T) {
	pollInterval = time.Millisecond
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		setup func(f *fakeEngine)
		want  string
	}{
		{"unhealthy", func(f *fakeEngine) { f.health["demo-db-1"] = container.Unhealthy; f.exitCode["demo-init-1"] = 0 }, "is unhealthy"},
		{"init failed", func(f *fakeEngine) { f.health["demo-db-1"] = container.Healthy; f.exitCode["demo-init-1"] = 3 }, "didn't complete successfully: exit 3"},
		{"no healthcheck", func(f *fakeEngine) { f.exitCode["demo-init-1"] = 0 }, "has no healthcheck"},
	} {
		f := newFakeEngine()
		tt.setup(f)
		r, _ := newRunner(t, f, stackYAML)
		err := r.Up(ctx, UpOptions{})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

func TestEnsureImage(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	r, _ := newRunner(t, f, "services:\n  a: {image: x}\n  b: {build: .}\n")
	a, _ := r.Project.GetService("a")
	b, _ := r.Project.GetService("b")
	if _, err := r.ensureImage(ctx, a, "never"); err == nil {
		t.Fatal("never with no image")
	}
	if id, err := r.ensureImage(ctx, a, ""); err != nil || !slices.Equal(f.pulled, []string{"x"}) || id != "sha256:x" {
		t.Fatalf("missing: %q %v %v", id, err, f.pulled)
	}
	if _, err := r.ensureImage(ctx, a, ""); err != nil || len(f.pulled) != 1 {
		t.Fatalf("present: %v %v", err, f.pulled)
	}
	for _, p := range []string{"always", "refresh", "daily"} {
		if _, err := r.ensureImage(ctx, a, p); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if len(f.pulled) != 4 {
		t.Fatalf("always/refresh/daily pull: %v", f.pulled)
	}
	if _, err := r.ensureImage(ctx, b, ""); err == nil || !strings.Contains(err.Error(), "sax cmm build b") {
		t.Fatalf("build: %v", err)
	}
	f.images["demo-b"] = true
	if _, err := r.ensureImage(ctx, b, "always"); err != nil {
		t.Fatalf("built image with always: %v", err)
	}
	f.pullStreamErr = "no matching manifest for linux/arm64"
	delete(f.images, "x")
	if _, err := r.ensureImage(ctx, a, ""); err == nil || !strings.Contains(err.Error(), "no matching manifest") {
		t.Fatalf("error in the pull stream lost: %v", err)
	}
	if !ValidPull("weekly") || ValidPull("sometimes") {
		t.Fatal("ValidPull")
	}
}

func TestPs(t *testing.T) {
	f := newFakeEngine()
	r, _ := newRunner(t, f, "services:\n  a: {image: x}\n  b: {image: y}\n")
	f.images["x"], f.images["y"] = true, true
	if err := r.Up(context.Background(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := r.Ps(context.Background(), &out, PsOptions{Services: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "demo-b-1") || strings.Contains(out.String(), "demo-a-1") {
		t.Fatalf("ps = %s", out.String())
	}
	out.Reset()
	if err := r.Ps(context.Background(), &out, PsOptions{Quiet: true, All: true}); err != nil || strings.Count(out.String(), "\n") != 2 {
		t.Fatalf("ps -q = %q %v", out.String(), err)
	}
}

func TestPortsTextAndHelpers(t *testing.T) {
	got := portsText([]container.PortSummary{{PrivatePort: 80, PublicPort: 8080, Type: "tcp"}, {PrivatePort: 53, Type: "udp"}})
	if got != "0.0.0.0:8080->80/tcp, 53/udp" {
		t.Fatalf("ports = %q", got)
	}
	if shorten("abcdef", 4) != "abc…" || shorten("ab", 4) != "ab" {
		t.Fatal("shorten")
	}
	s := types.ServiceConfig{Name: "a", WorkloadSpec: types.WorkloadSpec{DependsOn: types.DependsOnConfig{"b": {Condition: "service_healthy", Restart: true}, "a0": {Condition: "service_started"}}}}
	if dependsOnLabel(s) != "a0:service_started:false,b:service_healthy:true" {
		t.Fatalf("depends_on label = %q", dependsOnLabel(s))
	}
	h1, _ := serviceHash(s)
	s.Scale = new(int)
	h2, _ := serviceHash(s)
	if h1 != h2 {
		t.Fatal("scale changed the hash")
	}
}

func TestNetworksAndVolumes(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, `
services:
  a: {image: x, networks: [lan, ext], volumes: [v:/v, shared:/s]}
networks:
  lan:
    internal: true
    labels: {k: v}
    ipam: {config: [{subnet: 10.9.0.0/24, gateway: 10.9.0.1, ip_range: 10.9.0.128/25, aux_addresses: {r: 10.9.0.2}}]}
  ext: {external: true, name: corp}
volumes:
  v: {}
  shared: {external: true}
`)
	if err := r.Up(ctx, UpOptions{}); err == nil || !strings.Contains(err.Error(), "network corp declared as external") {
		t.Fatalf("missing external network: %v", err)
	}
	f.networks["corp"] = map[string]string{}
	if err := r.Up(ctx, UpOptions{}); err == nil || !strings.Contains(err.Error(), `external volume "shared" not found`) {
		t.Fatalf("missing external volume: %v", err)
	}
	f.volumes["shared"] = map[string]string{}
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.networks["demo_lan"][labelNetwork] != "lan" || f.networks["demo_lan"]["k"] != "v" {
		t.Fatalf("network labels = %v", f.networks["demo_lan"])
	}
	o, err := networkOptions("demo", "lan", r.Project.Networks["lan"])
	if err != nil || !o.Internal || o.IPAM == nil || o.IPAM.Config[0].Gateway.String() != "10.9.0.1" ||
		o.IPAM.Config[0].IPRange.String() != "10.9.0.128/25" || o.IPAM.Config[0].AuxAddress["r"].String() != "10.9.0.2" {
		t.Fatalf("network options = %+v %v", o, err)
	}
	if _, err := ipamConfig(&types.IPAMPool{Subnet: "bogus"}); err == nil {
		t.Fatal("bad subnet accepted")
	}
	// a volume with the project's name but not made by it survives down -v
	f.volumes["demo_v"] = map[string]string{}
	if err := r.Down(ctx, DownOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.volumes["demo_v"]; !ok {
		t.Fatal("removed a volume the project did not create")
	}
	if _, ok := f.volumes["shared"]; !ok || f.networks["corp"] == nil {
		t.Fatal("removed an external resource")
	}
}

func TestConditionMet(t *testing.T) {
	h := func(s container.HealthStatus) *container.Health { return &container.Health{Status: s} }
	tests := []struct {
		cond string
		st   *container.State
		done bool
		bad  bool
	}{
		{types.ServiceConditionHealthy, nil, false, false},
		{types.ServiceConditionHealthy, &container.State{Running: true, Health: h(container.Starting)}, false, false},
		{types.ServiceConditionHealthy, &container.State{Running: false, Health: h(container.Starting), ExitCode: 1}, false, true},
		{types.ServiceConditionHealthy, &container.State{Running: true, Health: h(container.Healthy)}, true, false},
		{types.ServiceConditionCompletedSuccessfully, &container.State{Running: true}, false, false},
		{types.ServiceConditionCompletedSuccessfully, &container.State{Status: container.StateCreated}, false, false},
		{types.ServiceConditionCompletedSuccessfully, &container.State{Status: container.StateExited}, true, false},
		{"service_whatever", &container.State{}, false, true},
	}
	for i, tt := range tests {
		done, err := conditionMet("c", tt.cond, tt.st)
		if done != tt.done || (err != nil) != tt.bad {
			t.Errorf("%d: %v %v", i, done, err)
		}
	}
}

func TestPullErrorAndNetworkModes(t *testing.T) {
	f := newFakeEngine()
	f.pullErr = context.DeadlineExceeded
	r, _ := newRunner(t, f, "services:\n  a: {image: x, network_mode: host}\n  b: {image: y, network_mode: bridge2}\n")
	a, _ := r.Project.GetService("a")
	if _, err := r.ensureImage(context.Background(), a, ""); err == nil {
		t.Fatal("pull error lost")
	}
	if mode, nc, err := networking(r.Project, a, nil); err != nil || mode != "host" || nc != nil {
		t.Fatalf("host = %s %v %v", mode, nc, err)
	}
	b, _ := r.Project.GetService("b")
	if _, _, err := networking(r.Project, b, nil); err == nil {
		t.Fatal("unknown network_mode accepted")
	}
	c := types.ServiceConfig{Name: "c", ContainerSpec: types.ContainerSpec{NetworkMode: "container:abc"}}
	if mode, _, _ := networking(r.Project, c, nil); mode != "container:abc" {
		t.Fatalf("container mode = %s", mode)
	}
	if _, err := Connect("unix:///nonexistent.sock"); err != nil {
		t.Fatalf("connect is lazy: %v", err)
	}
}
