package plan

import (
	"reflect"
	"testing"

	"github.com/asc/sax/engine/saxvm/proto"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

func baseSpec() *specs.Spec {
	return &specs.Spec{
		Hostname: "web",
		Root:     &specs.Root{Path: "rootfs", Readonly: true},
		Process: &specs.Process{
			Terminal:    true,
			ConsoleSize: &specs.Box{Height: 30, Width: 100},
			Args:        []string{"/bin/sh", "-c", "echo hi"},
			Env:         []string{"PATH=/usr/bin:/bin", "A=1"},
			Cwd:         "/work",
			User:        specs.User{UID: 1000, GID: 1000, AdditionalGids: []uint32{10, 20}},
		},
		Mounts: []specs.Mount{
			{Destination: "/proc", Type: "proc", Source: "proc", Options: []string{"nosuid", "noexec", "nodev"}},
			{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "strictatime", "mode=755"}},
			{Destination: "/etc/resolv.conf", Type: "bind", Source: "/var/lib/sax/c/1/resolv.conf", Options: []string{"rbind", "ro"}},
			{Destination: "/data", Type: "none", Source: "/home/u/data", Options: []string{"rbind", "rprivate"}},
		},
	}
}

func TestBuild(t *testing.T) {
	p, err := Build(baseSpec())
	if err != nil {
		t.Fatal(err)
	}
	wantBinds := []Bind{
		{Source: "/var/lib/sax/c/1/resolv.conf", Rel: "m/0", ReadOnly: true, Recursive: true},
		{Source: "/home/u/data", Rel: "m/1", Recursive: true},
	}
	if !reflect.DeepEqual(p.Binds, wantBinds) {
		t.Fatalf("binds %+v", p.Binds)
	}
	wantMounts := []proto.Mount{
		{Dest: "/proc", Type: "proc", Source: "proc", Options: []string{"nosuid", "noexec", "nodev"}},
		{Dest: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "strictatime", "mode=755"}},
		{Dest: "/etc/resolv.conf", Source: "m/0", Bind: true, Options: []string{"ro"}},
		{Dest: "/data", Source: "m/1", Bind: true},
	}
	if !reflect.DeepEqual(p.Setup.Mounts, wantMounts) {
		t.Fatalf("mounts %+v", p.Setup.Mounts)
	}
	if p.Setup.Hostname != "web" || !p.Setup.Readonly {
		t.Fatalf("setup %+v", p.Setup)
	}
	if err := p.Setup.Validate(); err != nil {
		t.Fatal(err)
	}
	want := proto.Request{
		ID: InitID, Args: []string{"/bin/sh", "-c", "echo hi"}, Env: []string{"PATH=/usr/bin:/bin", "A=1"},
		Cwd: "/work", UID: 1000, GID: 1000, Groups: []uint32{10, 20}, TTY: true, Size: proto.Size{Rows: 30, Cols: 100},
	}
	if !reflect.DeepEqual(p.Init, want) {
		t.Fatalf("init %+v", p.Init)
	}
}

func TestBuildDefaults(t *testing.T) {
	s := baseSpec()
	s.Process.Cwd = ""
	s.Process.ConsoleSize = nil
	s.Process.Terminal = false
	p, err := Build(s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Init.Cwd != "/" || p.Init.TTY || p.Init.Size != (proto.Size{}) {
		t.Fatalf("init %+v", p.Init)
	}
}

func TestBuildRefuses(t *testing.T) {
	for name, mut := range map[string]func(*specs.Spec){
		"no process":    func(s *specs.Spec) { s.Process = nil },
		"no args":       func(s *specs.Spec) { s.Process.Args = nil },
		"relative dest": func(s *specs.Spec) { s.Mounts[0].Destination = "proc" },
		"relative bind": func(s *specs.Spec) { s.Mounts[3].Source = "data" },
		"no root":       func(s *specs.Spec) { s.Root = nil },
	} {
		s := baseSpec()
		mut(s)
		if _, err := Build(s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestIsBind(t *testing.T) {
	cases := map[string]struct {
		m    specs.Mount
		want bool
	}{
		"type bind":  {specs.Mount{Type: "bind"}, true},
		"rbind opt":  {specs.Mount{Type: "none", Options: []string{"rbind"}}, true},
		"bind opt":   {specs.Mount{Options: []string{"bind"}}, true},
		"tmpfs":      {specs.Mount{Type: "tmpfs"}, false},
		"other opts": {specs.Mount{Type: "proc", Options: []string{"nosuid"}}, false},
	}
	for name, c := range cases {
		if got := isBind(c.m); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestRequestLimits(t *testing.T) {
	mask := uint32(0o027)
	proc := &specs.Process{
		Args: []string{"sh"}, NoNewPrivileges: true,
		User:         specs.User{UID: 1, Umask: &mask},
		Capabilities: &specs.LinuxCapabilities{Bounding: []string{"CAP_CHOWN"}, Effective: []string{"CAP_CHOWN"}},
		Rlimits:      []specs.POSIXRlimit{{Type: "RLIMIT_NOFILE", Hard: 10, Soft: 5}},
	}
	r := Request("e1", proc)
	if !r.NoNewPrivs || r.Umask == nil || *r.Umask != mask || r.Caps == nil || r.Caps.Bounding[0] != "CAP_CHOWN" {
		t.Fatalf("%+v", r)
	}
	if len(r.Rlimits) != 1 || r.Rlimits[0] != (proto.Rlimit{Type: "RLIMIT_NOFILE", Hard: 10, Soft: 5}) {
		t.Fatalf("%+v", r.Rlimits)
	}
	if Request("e2", &specs.Process{Args: []string{"sh"}}).Caps != nil {
		t.Fatal("caps without a spec set")
	}
}

func TestHardening(t *testing.T) {
	sp := baseSpec()
	sp.Linux = &specs.Linux{
		MaskedPaths: []string{"/proc/kcore"}, ReadonlyPaths: []string{"/proc/sys"},
		Seccomp: &specs.LinuxSeccomp{DefaultAction: specs.ActErrno},
	}
	p, err := Build(sp)
	if err != nil {
		t.Fatal(err)
	}
	if p.Setup.Masked[0] != "/proc/kcore" || p.Setup.ReadonlyPaths[0] != "/proc/sys" || p.Setup.Seccomp.DefaultAction != specs.ActErrno {
		t.Fatalf("%+v", p.Setup)
	}
	sp.Linux.MaskedPaths = []string{"relative"}
	if _, err := Build(sp); err == nil {
		t.Fatal("relative masked path accepted")
	}
}
