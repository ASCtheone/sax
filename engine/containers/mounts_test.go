package containers

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func TestParseBind(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Mount
		bad  bool
	}{
		{in: "/src:/dst", want: Mount{Type: mount.TypeBind, Source: "/src", Destination: "/dst", RW: true, Propagation: "rprivate"}},
		{in: "/src/:/dst/:ro,z", want: Mount{Type: mount.TypeBind, Source: "/src", Destination: "/dst", Mode: "ro,z", Propagation: "rprivate"}},
		{in: "/src:/dst:rshared", want: Mount{Type: mount.TypeBind, Source: "/src", Destination: "/dst", RW: true, Mode: "rshared", Propagation: "rshared"}},
		{in: "data:/var/lib/x:nocopy", want: Mount{Type: mount.TypeVolume, Source: "data", Destination: "/var/lib/x", RW: true, Mode: "nocopy", NoCopy: true}},
		{in: "data:/x:cached", want: Mount{Type: mount.TypeVolume, Source: "data", Destination: "/x", RW: true, Mode: "cached"}},
		{in: "/only", bad: true},
		{in: "a:b:c:d", bad: true},
		{in: ":/dst", bad: true},
		{in: "/src:rel", bad: true},
		{in: "/src:/", bad: true},
		{in: "/src:/dst:bogus", bad: true},
		{in: "/src:/dst:ro,rw", bad: true},
		{in: "/src:/dst:nocopy", bad: true},
		{in: "vol:/dst:shared", bad: true},
	} {
		got, err := parseBind(c.in)
		if c.bad {
			if errs.Status(err) != 400 {
				t.Errorf("%q: want 400, got %v", c.in, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q = %+v %v, want %+v", c.in, got, err, c.want)
		}
	}
}

func TestParseMount(t *testing.T) {
	ok := []struct {
		in   mount.Mount
		want Mount
	}{
		{mount.Mount{Type: mount.TypeBind, Source: "/s", Target: "/t", ReadOnly: true, BindOptions: &mount.BindOptions{Propagation: mount.PropagationSlave}},
			Mount{Type: mount.TypeBind, Source: "/s", Destination: "/t", Propagation: "slave"}},
		{mount.Mount{Type: mount.TypeVolume, Target: "/t", VolumeOptions: &mount.VolumeOptions{NoCopy: true}},
			Mount{Type: mount.TypeVolume, Destination: "/t", RW: true, NoCopy: true, Anonymous: true}},
		{mount.Mount{Type: mount.TypeTmpfs, Target: "/run", TmpfsOptions: &mount.TmpfsOptions{SizeBytes: 1 << 20, Mode: 0o1777}},
			Mount{Type: mount.TypeTmpfs, Destination: "/run", RW: true, Tmpfs: []string{"noexec", "nosuid", "nodev", "size=1048576", "mode=1777", "rw"}}},
	}
	for _, c := range ok {
		got, err := parseMount(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v = %+v %v, want %+v", c.in, got, err, c.want)
		}
	}
	for _, in := range []mount.Mount{
		{Type: mount.TypeBind, Source: "rel", Target: "/t"},
		{Type: mount.TypeBind, Source: "/s", Target: "/t", VolumeOptions: &mount.VolumeOptions{}},
		{Type: mount.TypeBind, Source: "/s", Target: "/t", BindOptions: &mount.BindOptions{NonRecursive: true}},
		{Type: mount.TypeVolume, Source: "v", Target: "/t", VolumeOptions: &mount.VolumeOptions{Subpath: "x"}},
		{Type: mount.TypeVolume, Source: "v", Target: "/t", VolumeOptions: &mount.VolumeOptions{DriverConfig: &mount.Driver{Name: "nfs"}}},
		{Type: mount.TypeVolume, Source: "v", Target: "/t", TmpfsOptions: &mount.TmpfsOptions{}},
		{Type: mount.TypeTmpfs, Source: "x", Target: "/t"},
		{Type: mount.TypeTmpfs, Target: "/t", TmpfsOptions: &mount.TmpfsOptions{SizeBytes: -1}},
		{Type: mount.TypeTmpfs, Target: "/t", BindOptions: &mount.BindOptions{}},
		{Type: mount.TypeImage, Source: "alpine", Target: "/t"},
		{Type: mount.TypeBind, Source: "/s"},
	} {
		if _, err := parseMount(in); errs.Status(err) != 400 {
			t.Errorf("%+v: want 400, got %v", in, err)
		}
	}
}

func TestParseTmpfs(t *testing.T) {
	m, err := parseTmpfs("/run", "rw,exec,size=64m")
	if err != nil || !reflect.DeepEqual(m.Tmpfs, []string{"nosuid", "nodev", "exec", "size=64m", "rw"}) {
		t.Fatalf("tmpfs = %+v %v", m, err)
	}
	if m, _ := parseTmpfs("/x", "ro"); m.RW || m.Tmpfs[len(m.Tmpfs)-1] != "ro" {
		t.Fatalf("ro tmpfs = %+v", m)
	}
	for _, c := range [][2]string{{"rel", ""}, {"/x", "a,,b"}} {
		if _, err := parseTmpfs(c[0], c[1]); errs.Status(err) != 400 {
			t.Errorf("%v: %v", c, err)
		}
	}
}

func TestMountsAtCreate(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	host := t.TempDir()
	missing := filepath.Join(host, "made", "by", "v")
	id := create(t, m, "app", container.Config{Image: "db"}, container.HostConfig{
		Binds:  []string{missing + ":/src:ro", "named:/data"},
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Target: "/data/cache"}},
		Tmpfs:  map[string]string{"/run": "size=1m"},
	})
	if fi, err := os.Stat(missing); err != nil || !fi.IsDir() {
		t.Fatalf("-v must create its source: %v", err)
	}
	if _, err := m.vols.Get("named"); err != nil {
		t.Fatalf("named volume not created: %v", err)
	}
	spec := rt.specs[id]
	var dsts []string
	for _, s := range spec.Mounts {
		dsts = append(dsts, s.Destination)
	}
	// parents first; /var/lib/db comes from the image's VOLUME
	if strings.Join(dsts, " ") != "/src /data /run /data/cache /var/lib/db" {
		t.Fatalf("spec mounts = %v", dsts)
	}
	byDst := map[string]MountSpec{}
	for _, s := range spec.Mounts {
		byDst[s.Destination] = s
	}
	if s := byDst["/src"]; s.Type != "bind" || s.Source != missing || !reflect.DeepEqual(s.Options, []string{"rbind", "rprivate", "ro"}) || s.CopyUp {
		t.Fatalf("bind spec = %+v", s)
	}
	if s := byDst["/data"]; s.Source != m.vols.Path("named") || !s.CopyUp {
		t.Fatalf("volume spec = %+v", s)
	}
	if s := byDst["/run"]; s.Type != "tmpfs" || s.Options[len(s.Options)-1] != "rw" {
		t.Fatalf("tmpfs spec = %+v", s)
	}
	insp, _ := m.InspectContainer(ctx, id)
	if _, ok := insp.Config.Volumes["/var/lib/db"]; !ok || len(insp.Mounts) != 5 {
		t.Fatalf("inspect = %+v %+v", insp.Config.Volumes, insp.Mounts)
	}
	for _, p := range insp.Mounts {
		if p.Destination == "/data" && (p.Name != "named" || p.Driver != "local" || !p.RW || p.Source != m.vols.Path("named")) {
			t.Fatalf("volume mount point = %+v", p)
		}
		if p.Destination == "/src" && (p.Source != missing || p.RW || p.Propagation != "rprivate" || p.Mode != "ro") {
			t.Fatalf("bind mount point = %+v", p)
		}
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if len(list[0].Mounts) != 5 {
		t.Fatalf("ps mounts = %+v", list[0].Mounts)
	}
	vl, _ := m.VolumeList(ctx, nil)
	if len(vl.Volumes) != 3 { // named + 2 anonymous
		t.Fatalf("volumes = %+v", vl.Volumes)
	}
	// volumes-from copies binds and volumes, not tmpfs, read-only on request
	other := create(t, m, "", container.Config{}, container.HostConfig{VolumesFrom: []string{"app:ro"}})
	oi, _ := m.InspectContainer(ctx, other)
	if len(oi.Mounts) != 4 {
		t.Fatalf("volumes-from = %+v", oi.Mounts)
	}
	for _, p := range oi.Mounts {
		if p.RW {
			t.Fatalf("volumes-from :ro left %s writable", p.Destination)
		}
	}
}

func TestMountErrors(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	ctx := context.Background()
	host := t.TempDir()
	for name, hc := range map[string]container.HostConfig{
		"duplicate":       {Binds: []string{host + ":/x", "v:/x"}},
		"duplicate tmpfs": {Binds: []string{host + ":/x"}, Tmpfs: map[string]string{"/x": ""}},
		"bad volume name": {Binds: []string{"a:/x"}},
		"--mount no src":  {Mounts: []mount.Mount{{Type: mount.TypeBind, Source: filepath.Join(host, "nope"), Target: "/x"}}},
		"bad from mode":   {VolumesFrom: []string{"x:rx"}},
		"relative volume": {},
	} {
		cfg := container.Config{Image: "alpine"}
		if name == "relative volume" {
			cfg.Volumes = map[string]struct{}{"rel": {}}
		}
		_, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{Config: &cfg, HostConfig: &hc}})
		if errs.Status(err) != 400 {
			t.Errorf("%s: want 400, got %v", name, err)
		}
	}
	if _, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{Config: &container.Config{Image: "alpine"},
		HostConfig: &container.HostConfig{VolumesFrom: []string{"ghost"}}}}); !errs.IsNotFound(err) {
		t.Fatalf("volumes-from ghost = %v", err)
	}
	// a failed create leaves no volume behind
	if vl, _ := m.VolumeList(ctx, nil); len(vl.Volumes) != 0 {
		t.Fatalf("leaked volumes: %+v", vl.Volumes)
	}
}

func TestVolumeLifecycle(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "keep", Labels: map[string]string{"app": "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{Name: "n", Driver: "nfs"}); !errs.IsNotFound(err) {
		t.Fatalf("unknown driver = %v", err)
	}
	if v, err := m.VolumeInspect(ctx, "keep"); err != nil || v.Driver != "local" || v.Scope != "local" || v.Labels["app"] != "x" || v.Mountpoint != m.vols.Path("keep") {
		t.Fatalf("inspect = %+v %v", v, err)
	}
	id := create(t, m, "c", container.Config{Image: "db"}, container.HostConfig{Binds: []string{"keep:/k"}})
	anon := ""
	insp, _ := m.InspectContainer(ctx, id)
	for _, p := range insp.Mounts {
		if p.Destination == "/var/lib/db" {
			anon = p.Name
		}
	}
	if len(anon) != 64 {
		t.Fatalf("anonymous volume = %q", anon)
	}
	if err := m.VolumeRemove(ctx, "keep", false); errs.Status(err) != 409 || !strings.Contains(err.Error(), "volume is in use") {
		t.Fatalf("rm in use = %v", err)
	}
	if err := m.VolumeRemove(ctx, "ghost", true); err != nil {
		t.Fatalf("rm -f missing = %v", err)
	}
	if err := m.VolumeRemove(ctx, "ghost", false); !errs.IsNotFound(err) {
		t.Fatalf("rm missing = %v", err)
	}
	for f, want := range map[string]int{"dangling=true": 0, "dangling=false": 2, "label=app=x": 1, "name=kee": 1, "driver=local": 2} {
		k, v, _ := strings.Cut(f, "=")
		vl, err := m.VolumeList(ctx, map[string][]string{k: {v}})
		if err != nil || len(vl.Volumes) != want {
			t.Errorf("filter %s = %d %v, want %d", f, len(vl.Volumes), err, want)
		}
	}
	if _, err := m.VolumeList(ctx, map[string][]string{"bogus": {"x"}}); errs.Status(err) != 400 {
		t.Fatalf("bad filter = %v", err)
	}
	// rm -v removes the anonymous volume, never the named one
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.vols.Get(anon); !errs.IsNotFound(err) {
		t.Fatalf("anonymous volume kept: %v", err)
	}
	if _, err := m.vols.Get("keep"); err != nil {
		t.Fatalf("named volume removed: %v", err)
	}
	// --rm takes anonymous volumes along when the container exits
	auto := create(t, m, "", container.Config{Image: "db"}, container.HostConfig{AutoRemove: true})
	ai, _ := m.InspectContainer(ctx, auto)
	autoVol := ai.Mounts[0].Name
	if err := m.StartContainer(ctx, auto); err != nil {
		t.Fatal(err)
	}
	rt.task(auto).exit(0)
	eventually(t, func() bool { _, err := m.vols.Get(autoVol); return errs.IsNotFound(err) })
	// prune: anonymous only, unless all=true
	if _, err := m.VolumeCreate(ctx, volume.CreateRequest{}); err != nil {
		t.Fatal(err)
	}
	rep, err := m.VolumePrune(ctx, nil)
	if err != nil || len(rep.VolumesDeleted) != 1 {
		t.Fatalf("prune = %+v %v", rep, err)
	}
	rep, _ = m.VolumePrune(ctx, map[string][]string{"all": {"true"}, "label": {"app=y"}})
	if len(rep.VolumesDeleted) != 0 {
		t.Fatalf("prune label = %+v", rep)
	}
	rep, _ = m.VolumePrune(ctx, map[string][]string{"all": {"1"}})
	if len(rep.VolumesDeleted) != 1 || rep.VolumesDeleted[0] != "keep" {
		t.Fatalf("prune all = %+v", rep)
	}
	if _, err := m.VolumePrune(ctx, map[string][]string{"dangling": {"x"}}); errs.Status(err) != 400 {
		t.Fatalf("bad prune filter = %v", err)
	}
}

func TestVolumeReviewFixes(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()

	// a rollback keeps a volume another container started using meanwhile
	req, _ := parseMounts(container.Config{}, container.HostConfig{Binds: []string{"shared:/x"}}, nil)
	m.volMu.Lock()
	_, undo, err := m.resolveMounts(req, []string{"shared:/x"})
	m.volMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	create(t, m, "user", container.Config{}, container.HostConfig{Binds: []string{"shared:/y"}})
	m.volMu.Lock()
	undo()
	m.volMu.Unlock()
	if _, err := m.vols.Get("shared"); err != nil {
		t.Fatalf("rollback removed a volume in use: %v", err)
	}

	// VOLUME /data/ and -v x:/data are one mount
	id := create(t, m, "", container.Config{Volumes: map[string]struct{}{"/data/": {}}}, container.HostConfig{Binds: []string{"xx:/data"}})
	if insp, _ := m.InspectContainer(ctx, id); len(insp.Mounts) != 1 || insp.Mounts[0].Name != "xx" || insp.Mounts[0].Mode != "z" {
		t.Fatalf("mounts = %+v", insp.Mounts)
	}
	mid := create(t, m, "", container.Config{}, container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: "xx", Target: "/m"}}})
	if insp, _ := m.InspectContainer(ctx, mid); insp.Mounts[0].Mode != "" {
		t.Fatalf("--mount mode = %q", insp.Mounts[0].Mode)
	}

	// --volumes-from: rm -v of the last user removes the anonymous volume
	a := create(t, m, "a", container.Config{Image: "db"}, container.HostConfig{})
	b := create(t, m, "b", container.Config{}, container.HostConfig{VolumesFrom: []string{"a"}})
	ai, _ := m.InspectContainer(ctx, a)
	anon := ai.Mounts[0].Name
	if err := m.RemoveContainer(ctx, a, api.RemoveOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.vols.Get(anon); err != nil {
		t.Fatalf("volume removed while b uses it: %v", err)
	}
	if err := m.RemoveContainer(ctx, b, api.RemoveOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.vols.Get(anon); !errs.IsNotFound(err) {
		t.Fatalf("shared anonymous volume leaked: %v", err)
	}

	// a plain rm of a --rm container keeps its volumes: only the engine's
	// own auto-removal takes them
	auto := create(t, m, "", container.Config{Image: "db"}, container.HostConfig{AutoRemove: true})
	au, _ := m.InspectContainer(ctx, auto)
	if err := m.RemoveContainer(ctx, auto, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.vols.Get(au.Mounts[0].Name); err != nil {
		t.Fatalf("plain rm removed a --rm container's volume: %v", err)
	}
}
