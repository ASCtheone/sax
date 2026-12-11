package cmm

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/network"
)

func TestNewImageRecreates(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, "services:\n  a: {image: x}\n")
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	f.imageIDs["x"] = "sha256:newer" // e.g. pulled again
	f.log = nil
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.log, "create demo-a-1") {
		t.Fatalf("a new image did not recreate: %v", f.log)
	}
}

func TestServiceRefs(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, _ := newRunner(t, f, `
services:
  db: {image: x}
  sidecar:
    image: x
    network_mode: service:db
    pid: service:db
    ipc: service:db
    volumes_from: [db:ro, "container:legacy"]
`)
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	var db, side *fakeCtr
	for _, c := range f.containers {
		switch c.name {
		case "demo-db-1":
			db = c
		case "demo-sidecar-1":
			side = c
		}
	}
	hc := side.opts.HostConfig
	if string(hc.PidMode) != "container:"+db.id || string(hc.IpcMode) != "container:"+db.id ||
		string(hc.NetworkMode) != "container:"+db.id || !slices.Equal(hc.VolumesFrom, []string{db.id + ":ro", "legacy"}) {
		t.Fatalf("refs = pid %s ipc %s net %s vf %v", hc.PidMode, hc.IpcMode, hc.NetworkMode, hc.VolumesFrom)
	}
	// db recreated: the sidecar joining its network is recreated too
	r.Project.Services["db"] = withEnv(r.Project.Services["db"], "X=1")
	f.log = nil
	if err := r.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.log, "create demo-sidecar-1") {
		t.Fatalf("sidecar kept the old network: %v", f.log)
	}
	if _, err := resolveServiceRefs(types.ServiceConfig{Name: "s", ContainerSpec: types.ContainerSpec{Pid: "service:db"}}, nil); err == nil {
		t.Fatal("unresolvable service ref accepted")
	}
}

func withEnv(s types.ServiceConfig, kv string) types.ServiceConfig {
	s.Environment = types.NewMappingWithEquals([]string{kv})
	return s
}

func TestExposeRangesAndBindSpec(t *testing.T) {
	ports, err := expandPorts("3000-3002")
	if err != nil || len(ports) != 3 || ports[2] != network.MustParsePort("3002/tcp") {
		t.Fatalf("range = %v %v", ports, err)
	}
	if _, err := expandPorts("x-y"); err == nil {
		t.Fatal("bad range accepted")
	}
	v := types.ServiceVolumeConfig{Source: "/h", Target: "/c", ReadOnly: true, Bind: &types.ServiceVolumeBind{SELinux: "z", Propagation: "rshared"}}
	if got := bindSpec(v); got != "/h:/c:ro,z,rshared" {
		t.Fatalf("bind = %q", got)
	}
	if got := bindSpec(types.ServiceVolumeConfig{Source: "/h", Target: "/c"}); got != "/h:/c" {
		t.Fatalf("plain bind = %q", got)
	}
	if _, err := parsePlatform("linux"); err == nil {
		t.Fatal("bad platform accepted")
	}
	if p, err := parsePlatform("linux/arm/v7"); err != nil || p.Variant != "v7" {
		t.Fatalf("platform = %+v %v", p, err)
	}
}

func TestDownLeftovers(t *testing.T) {
	ctx := context.Background()
	f := newFakeEngine()
	f.images["x"] = true
	r, out := newRunner(t, f, "services:\n  a: {image: x}\n  tool: {image: x, profiles: [dev]}\n")
	// a container of the profile-disabled service, and an orphan
	r2, _ := newRunner(t, f, "services:\n  a: {image: x}\n  tool: {image: x, profiles: [dev]}\n  gone: {image: x}\n")
	r2.Project, _ = r2.Project.WithProfiles([]string{"dev"})
	if err := r2.Up(ctx, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	f.netInUse["demo_default"] = true
	if err := r.Down(ctx, DownOptions{}); err != nil {
		t.Fatalf("down with a network in use: %v", err)
	}
	names := []string{}
	for _, c := range f.containers {
		names = append(names, c.name)
	}
	if !slices.Equal(names, []string{"demo-gone-1"}) {
		t.Fatalf("left = %v (want only the orphan)", names)
	}
	if !strings.Contains(out.String(), "Resource is still in use") || !strings.Contains(out.String(), "orphan container (demo-gone-1)") {
		t.Fatalf("out = %s", out)
	}
}

func TestCheckSupportedMore(t *testing.T) {
	two := 2
	p := &types.Project{Services: types.Services{
		"a": {Name: "a", ContainerName: "fixed", Scale: &two, Links: []string{"db:database"}, ExternalLinks: []string{"x"},
			ContainerSpec: types.ContainerSpec{Networks: map[string]*types.ServiceNetworkConfig{"n": {Ipv6Address: "::1"}},
				Secrets: []types.ServiceSecretConfig{{Source: "ext"}}}},
	}, Secrets: types.Secrets{"ext": {External: true}}}
	err := checkSupported(p)
	for _, want := range []string{"container_name", "links: alias", "external_links", "ipv6_address", "secrets.ext"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}
