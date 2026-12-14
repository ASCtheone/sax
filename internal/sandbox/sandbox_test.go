package sandbox

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/mount"
)

func TestValidAndDefaultName(t *testing.T) {
	for _, ok := range []string{"a", "sandbox-x", "A.b_c-1"} {
		if err := ValidName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "a b", "a/b", strings.Repeat("a", 65)} {
		if ValidName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	tests := map[string]string{
		"/home/me/My Project":           "sandbox-my-project",
		"/":                             "sandbox",
		"/x/__":                         "sandbox",
		"/x/" + strings.Repeat("b", 60): "sandbox-" + strings.Repeat("b", 48),
	}
	for in, want := range tests {
		if got := DefaultName(in); got != want || ValidName(got) != nil {
			t.Errorf("DefaultName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAllowSpec(t *testing.T) {
	if got := AllowSpec([]string{"a.com, b.com", " ", "*.c.org"}); got != "a.com,b.com,*.c.org" {
		t.Fatalf("AllowSpec = %q", got)
	}
	if AllowSpec(nil) != "" {
		t.Fatal("no rules: empty (deny all)")
	}
}

func TestProxyEnv(t *testing.T) {
	env := ProxyEnv("10.5.0.1:3128")
	for _, want := range []string{"HTTPS_PROXY=http://10.5.0.1:3128", "http_proxy=http://10.5.0.1:3128", "NO_PROXY=localhost,127.0.0.1,::1"} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s: %v", want, env)
		}
	}
}

func baseOptions() Options {
	return Options{Name: "sb", Image: "alpine", Cmd: []string{"sh"}, Workspace: "/home/me/proj",
		Allow: []string{"github.com", "*.npmjs.org"}, Env: []string{"A=1"}, User: "1000", TTY: true, Width: 80, Height: 24}
}

func TestRunAttached(t *testing.T) {
	f := newFake()
	f.output, f.exitCode = "hello\n", 3
	var out, errOut bytes.Buffer
	o := baseOptions()
	o.TTY = false
	code, err := Run(context.Background(), f, o, strings.NewReader(""), &out, &errOut)
	if err != nil || code != 3 || out.String() != "hello\n" {
		t.Fatalf("run = %d %v, out %q", code, err, out.String())
	}
	if len(f.pulled) != 1 || !strings.Contains(errOut.String(), "Pulling alpine") {
		t.Fatalf("missing image must be pulled: %v %q", f.pulled, errOut.String())
	}
	n := f.networks["sax-sandbox-sb"]
	if !n.Internal || n.Options[OptEgressAllow] != "github.com,*.npmjs.org" || n.Labels[LabelName] != "sb" {
		t.Fatalf("network = %+v", n)
	}
	c := f.containers["sb"]
	cfg, hc := c.Config, c.HostConfig
	if cfg.WorkingDir != "/home/me/proj" || cfg.User != "1000" || cfg.Labels[LabelWorkspace] != "/home/me/proj" || !cfg.OpenStdin {
		t.Fatalf("config = %+v", cfg)
	}
	if !slices.Contains(cfg.Env, "HTTPS_PROXY=http://172.30.0.1:3128") || !slices.Contains(cfg.Env, "A=1") || !slices.Contains(cfg.Env, "SAX_SANDBOX=sb") {
		t.Fatalf("env = %v", cfg.Env)
	}
	if want := (mount.Mount{Type: mount.TypeBind, Source: "/home/me/proj", Target: "/home/me/proj"}); len(hc.Mounts) != 1 || hc.Mounts[0] != want {
		t.Fatalf("mounts = %+v", hc.Mounts)
	}
	if string(hc.NetworkMode) != "sax-sandbox-sb" || c.NetworkingConfig.EndpointsConfig["sax-sandbox-sb"] == nil {
		t.Fatalf("network mode %q", hc.NetworkMode)
	}
	if len(f.containers) != 1 {
		t.Fatal("without --rm the sandbox stays")
	}
}

func TestRunTTYRmAndRecreate(t *testing.T) {
	f := newFake()
	f.images["alpine"] = true
	o := baseOptions()
	o.Rm, o.Workspace = true, ""
	restored := false
	o.BeforeAttach = func() (func(), error) { return func() { restored = true }, nil }
	// a leftover network of this sandbox is replaced with the new policy
	f.networks["sax-sandbox-sb"] = networkOptions(Options{Name: "sb", Allow: []string{"old.com"}})
	code, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil || code != 0 || !restored {
		t.Fatalf("run = %d %v restored %v", code, err, restored)
	}
	c := f.containers["sb"]
	if c.Config != nil {
		t.Fatal("--rm must remove the container")
	}
	if len(f.networks) != 0 || len(f.pulled) != 0 {
		t.Fatalf("--rm must remove the network, and a present image is not pulled: %v %v", f.networks, f.pulled)
	}
	want := []string{"network rm sax-sandbox-sb", "network create sax-sandbox-sb", "create sb", "rm sb", "network rm sax-sandbox-sb"}
	if !slices.Equal(f.log, want) {
		t.Fatalf("log = %v", f.log)
	}
}

func TestRunDetached(t *testing.T) {
	f := newFake()
	f.images["alpine"] = true
	o := baseOptions()
	o.Detach = true
	var out bytes.Buffer
	if _, err := Run(context.Background(), f, o, nil, &out, &out); err != nil || out.String() != "sb\n" {
		t.Fatalf("detached = %v %q", err, out.String())
	}
	if !slices.Equal(f.started, []string{"sb"}) || f.containers["sb"].Config.OpenStdin {
		t.Fatalf("started %v", f.started)
	}
	infos, err := List(context.Background(), f)
	if err != nil || len(infos) != 1 || infos[0] != (Info{Name: "sb", Image: "alpine", State: "running", Workspace: "/home/me/proj"}) {
		t.Fatalf("list = %+v %v", infos, err)
	}
	if f.listed.Filters["label"][LabelName] != true || !f.listed.All {
		t.Fatalf("list filter %+v", f.listed)
	}
	if err := Remove(context.Background(), f, "sb"); err != nil || len(f.containers) != 0 || len(f.networks) != 0 {
		t.Fatalf("remove = %v", err)
	}
	if err := Remove(context.Background(), f, "sb"); err != nil {
		t.Fatalf("removing a gone sandbox is fine: %v", err)
	}
}

func TestRunErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(*fakeEngine, *Options)
		want  string
	}{
		{"bad name", func(_ *fakeEngine, o *Options) { o.Name = "-x" }, "invalid sandbox name"},
		{"no image", func(_ *fakeEngine, o *Options) { o.Image = "" }, "image is required"},
		{"inspect", func(f *fakeEngine, _ *Options) { f.inspectErr = errors.New("down") }, "inspect image"},
		{"pull", func(f *fakeEngine, _ *Options) { f.pullErr = errors.New("denied") }, "pull alpine: denied"},
		{"pull stream", func(f *fakeEngine, _ *Options) { f.streamErr = "no manifest" }, "no manifest"},
		{"foreign network", func(f *fakeEngine, _ *Options) {
			f.images["alpine"] = true
			f.networks["sax-sandbox-sb"] = networkOptions(Options{Name: "other"})
		}, "not a sax sandbox"},
		{"rm with detach", func(_ *fakeEngine, o *Options) { o.Rm, o.Detach = true, true }, "--rm needs an attached run"},
		{"sandbox exists", func(f *fakeEngine, o *Options) {
			f.containers["sb"] = createOptions(*o, "sax-sandbox-sb", "10.0.0.1:3128", CAFiles{})
		}, "sandbox rm sb"},
		{"foreign container", func(f *fakeEngine, _ *Options) { f.foreign = map[string]bool{"sb": true} }, "not a sax sandbox"},
		{"container inspect", func(f *fakeEngine, _ *Options) { f.ctrInspErr = errors.New("down") }, "inspect container sb"},
		{"running", func(f *fakeEngine, _ *Options) {
			f.images["alpine"] = true
			f.networks["sax-sandbox-sb"] = networkOptions(Options{Name: "sb"})
			f.netInUse["sax-sandbox-sb"] = true
		}, "still exists"},
		{"no gateway", func(f *fakeEngine, _ *Options) { f.images["alpine"], f.noGateway = true, true }, "no gateway"},
		{"create", func(f *fakeEngine, _ *Options) { f.images["alpine"], f.createErr = true, errors.New("conflict") }, "create sandbox sb"},
	}
	for _, c := range cases {
		f := newFake()
		o := baseOptions()
		c.setup(f, &o)
		_, err := Run(ctx, f, o, nil, &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if c.name == "no gateway" || c.name == "create" {
			if _, ok := f.networks["sax-sandbox-sb"]; ok {
				t.Errorf("%s: the network must be cleaned up", c.name)
			}
		}
	}
}

func TestRemoveErrors(t *testing.T) {
	f := newFake()
	f.networks["sax-sandbox-sb"] = networkOptions(Options{Name: "sb"})
	f.netInUse["sax-sandbox-sb"] = true
	if err := Remove(context.Background(), f, "sb"); err == nil || !strings.Contains(err.Error(), "remove sandbox network") {
		t.Fatalf("remove = %v", err)
	}
}

func TestRemoveLeavesOthersAlone(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.foreign = map[string]bool{"db": true}
	if err := Remove(ctx, f, "db"); !errors.Is(err, ErrNotSandbox) || len(f.log) != 0 {
		t.Fatalf("a foreign container must not be removed: %v %v", err, f.log)
	}
	f = newFake()
	f.networks["sax-sandbox-x"] = networkOptions(Options{Name: "other"})
	if err := Remove(ctx, f, "x"); !errors.Is(err, ErrNotSandbox) || len(f.networks) != 1 {
		t.Fatalf("a foreign network must not be removed: %v", err)
	}
	f = newFake()
	f.ctrInspErr = errors.New("down")
	if err := Remove(ctx, f, "x"); err == nil || !strings.Contains(err.Error(), "inspect container") {
		t.Fatalf("remove = %v", err)
	}
}

func TestDetachedStartFailureCleansUp(t *testing.T) {
	f := newFake()
	f.images["alpine"] = true
	f.startErr = errors.New("no runtime")
	o := baseOptions()
	o.Detach = true
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no runtime") {
		t.Fatalf("run = %v", err)
	}
	if len(f.containers) != 0 || len(f.networks) != 0 {
		t.Fatalf("leaked %v %v", f.containers, f.networks)
	}
}

func TestHardeningAndEnginePort(t *testing.T) {
	f := newFake()
	f.images["alpine"], f.egressPort = true, "4000"
	o := baseOptions()
	o.Detach = true
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	hc := f.containers["sb"].HostConfig
	if !slices.Equal(hc.CapDrop, []string{"ALL"}) || slices.Contains(hc.CapAdd, "NET_RAW") || slices.Contains(hc.CapAdd, "NET_ADMIN") ||
		!slices.Contains(hc.CapAdd, "CHOWN") || !slices.Equal(hc.SecurityOpt, []string{"no-new-privileges"}) {
		t.Fatalf("hardening: drop %v add %v sec %v", hc.CapDrop, hc.CapAdd, hc.SecurityOpt)
	}
	if !slices.Contains(f.containers["sb"].Config.Env, "HTTPS_PROXY=http://172.30.0.1:4000") {
		t.Fatalf("the engine's recorded port must be used: %v", f.containers["sb"].Config.Env)
	}
}
