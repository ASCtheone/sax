package containerd

import (
	"context"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/platforms"
	"github.com/moby/moby/api/types/image"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	saxc "github.com/asc/sax/engine/containers"
)

func applySpec(t *testing.T, opts []oci.SpecOpts) *oci.Spec {
	t.Helper()
	s := &oci.Spec{Process: &specs.Process{Capabilities: &specs.LinuxCapabilities{Bounding: []string{"CAP_CHOWN", "CAP_KILL"}}},
		Linux: &specs.Linux{Namespaces: []specs.LinuxNamespace{{Type: specs.NetworkNamespace}, {Type: specs.PIDNamespace}}}}
	for _, o := range opts {
		if err := o(context.Background(), nil, &containers.Container{}, s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestSpecOpts(t *testing.T) {
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/bin/sleep", Args: []string{"9"}, Env: []string{"A=1"},
		Hostname: "h1", Domainname: "example.org", TTY: true, ReadOnly: true, CapAdd: []string{"net_admin"}, CapDrop: []string{"CAP_KILL"}}))
	if strings.Join(s.Process.Args, " ") != "/bin/sleep 9" || s.Process.Cwd != "/" || !s.Process.Terminal || s.Hostname != "h1" || s.Domainname != "example.org" {
		t.Fatalf("process = %+v host=%s", s.Process, s.Hostname)
	}
	if strings.Join(s.Process.Env, " ") != "A=1 TERM=xterm" || s.Root == nil || !s.Root.Readonly {
		t.Fatalf("env/root = %v %+v", s.Process.Env, s.Root)
	}
	caps := strings.Join(s.Process.Capabilities.Bounding, ",")
	if !strings.Contains(caps, "CAP_NET_ADMIN") || strings.Contains(caps, "CAP_KILL") {
		t.Fatalf("caps = %s", caps)
	}
}

func TestSpecGroupAdd(t *testing.T) {
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", GroupAdd: []string{"1001", "1002", "1001"}}))
	if got := s.Process.User.AdditionalGids; len(got) != 2 || got[0] != 1001 || got[1] != 1002 {
		t.Fatalf("gids %v", got)
	}
	bad := &oci.Spec{}
	if err := withGroupAdd([]string{"wheel"})(context.Background(), nil, &containers.Container{}, bad); err == nil {
		t.Fatal("a group name passed")
	}
}

func TestSpecSysctls(t *testing.T) {
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Sysctls: map[string]string{"kernel.shm_rmid_forced": "1"}}))
	if s.Linux.Sysctl["kernel.shm_rmid_forced"] != "1" {
		t.Fatalf("sysctls %v", s.Linux.Sysctl)
	}
	if s = applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"})); len(s.Linux.Sysctl) != 0 {
		t.Fatalf("sysctls without any: %v", s.Linux.Sysctl)
	}
	bare := &oci.Spec{}
	if err := withSysctls(map[string]string{"a": "b"})(context.Background(), nil, &containers.Container{}, bare); err != nil || bare.Linux.Sysctl["a"] != "b" {
		t.Fatalf("a spec without Linux: %v %+v", err, bare.Linux)
	}
}

// dockerd mounts nothing on /run: images ship files there (mariadb's
// /run/mysqld); containerd's default spec has a tmpfs on it.
func TestSpecNoRunTmpfs(t *testing.T) {
	withDefaultRun := func(opts []oci.SpecOpts) []oci.SpecOpts { // as oci.WithDefaultSpec makes it
		seed := func(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
			s.Mounts = []specs.Mount{{Destination: "/proc", Type: "proc"}, {Destination: "/run", Type: "tmpfs", Source: "tmpfs"}}
			return nil
		}
		return append([]oci.SpecOpts{seed}, opts...)
	}
	s := applySpec(t, withDefaultRun(specOpts(saxc.CreateSpec{Path: "/bin/true"})))
	for _, m := range s.Mounts {
		if m.Destination == "/run" {
			t.Fatalf("default /run mount kept: %+v", m)
		}
	}
	s = applySpec(t, withDefaultRun(specOpts(saxc.CreateSpec{Path: "/bin/true", Mounts: []saxc.MountSpec{{Type: "tmpfs", Source: "tmpfs", Destination: "/run"}}})))
	n := 0
	for _, m := range s.Mounts {
		if m.Destination == "/run" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("--tmpfs /run mounted %d times", n)
	}
}

func TestSpecHostNetwork(t *testing.T) {
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", HostNetwork: true, WorkingDir: "/srv"}))
	for _, ns := range s.Linux.Namespaces {
		if ns.Type == specs.NetworkNamespace {
			t.Fatal("host network must drop the network namespace")
		}
	}
	if s.Process.Cwd != "/srv" {
		t.Fatalf("cwd = %s", s.Process.Cwd)
	}
	var hosts bool
	for _, m := range s.Mounts {
		hosts = hosts || m.Destination == "/etc/hosts"
	}
	if !hosts {
		t.Fatal("host network should share /etc/hosts")
	}
	own := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"}))
	if len(own.Linux.Namespaces) != 3 || own.Linux.Namespaces[0].Type != specs.NetworkNamespace { // net, pid, cgroup
		t.Fatalf("own network namespace dropped: %+v", own.Linux.Namespaces)
	}
}

func TestSpecSandbox(t *testing.T) {
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", NetNS: "/run/sax/netns/c1",
		HostsFile: "/d/hosts", ResolvFile: "/d/resolv.conf", HostnameFile: "/d/hostname"}))
	var path string
	for _, ns := range s.Linux.Namespaces {
		if ns.Type == specs.NetworkNamespace {
			path = ns.Path
		}
	}
	if path != "/run/sax/netns/c1" {
		t.Fatalf("netns = %q", path)
	}
	got := map[string]string{}
	for _, m := range s.Mounts {
		if m.Type == "bind" {
			got[m.Destination] = m.Source
		}
	}
	if got["/etc/hosts"] != "/d/hosts" || got["/etc/resolv.conf"] != "/d/resolv.conf" || got["/etc/hostname"] != "/d/hostname" {
		t.Fatalf("mounts = %v", got)
	}
}

func TestSpecVMSandbox(t *testing.T) {
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", VMSandbox: "sb1"}))
	if s.Annotations[saxc.VMSandboxAnnotation] != "sb1" {
		t.Fatalf("annotations %v", s.Annotations)
	}
	if s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"})); s.Annotations[saxc.VMSandboxAnnotation] != "" {
		t.Fatalf("annotations %v", s.Annotations)
	}
}

func TestCapNames(t *testing.T) {
	if got := strings.Join(capNames([]string{"net_admin", "CAP_SYS_TIME"}), ","); got != "CAP_NET_ADMIN,CAP_SYS_TIME" {
		t.Fatalf("capNames = %s", got)
	}
	if !hasAll([]string{"x", "all"}) || hasAll(nil) {
		t.Fatal("hasAll")
	}
	if len(capOpts([]string{"ALL"}, []string{"ALL"})) != 2 || len(capOpts(nil, nil)) != 0 {
		t.Fatal("capOpts")
	}
}

func TestRunPlatform(t *testing.T) {
	native := platforms.DefaultSpec()
	if _, ok := runPlatform([]image.ManifestSummary{ms("linux/riscv64", true, 1)}, ""); ok {
		t.Fatal("a foreign-only image must not resolve without --platform")
	}
	mans := []image.ManifestSummary{ms("linux/riscv64", true, 1), ms(platforms.Format(native), true, 1), ms("linux/s390x", false, 0)}
	if p, ok := runPlatform(mans, ""); !ok || p.Architecture != native.Architecture {
		t.Fatalf("default = %+v", p)
	}
	if p, ok := runPlatform(mans, "linux/riscv64"); !ok || p.Architecture != "riscv64" {
		t.Fatalf("explicit = %+v", p)
	}
	if _, ok := runPlatform(mans, "linux/s390x"); ok {
		t.Fatal("platform without content must not resolve")
	}
	if _, ok := runPlatform(mans, "not a platform!"); ok {
		t.Fatal("bad platform accepted")
	}
}

func TestExecProcess(t *testing.T) {
	base := applySpec(t, specOpts(saxc.CreateSpec{Path: "/bin/sh", Env: []string{"PATH=/bin", "A=1"}, WorkingDir: "/srv"}))
	p, err := execProcess(context.Background(), nil, &containers.Container{}, base,
		saxc.ExecSpec{Args: []string{"ls", "-l"}, Env: []string{"A=2", "B=3"}, TTY: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Args, " ") != "ls -l" || !p.Terminal || p.Cwd != "/srv" {
		t.Fatalf("process = %+v", p)
	}
	if env := strings.Join(p.Env, " "); env != "PATH=/bin A=2 TERM=xterm B=3" {
		t.Fatalf("env = %s", env)
	}
	if strings.Join(base.Process.Args, " ") != "/bin/sh" || base.Process.Terminal || len(base.Process.Env) != 2 {
		t.Fatalf("base spec mutated: %+v", base.Process)
	}
	before := strings.Join(base.Process.Capabilities.Bounding, ",")
	p2, _ := execProcess(context.Background(), nil, &containers.Container{}, base, saxc.ExecSpec{Args: []string{"x"}, Cwd: "/tmp", Privileged: true})
	if p2.Cwd != "/tmp" || p2.Capabilities == base.Process.Capabilities {
		t.Fatalf("cwd/caps = %s %p", p2.Cwd, p2.Capabilities)
	}
	if goruntime.GOOS == "linux" && len(p2.Capabilities.Bounding) <= len(base.Process.Capabilities.Bounding) {
		t.Fatalf("privileged exec caps = %v", p2.Capabilities.Bounding)
	}
	if strings.Join(base.Process.Capabilities.Bounding, ",") != before {
		t.Fatal("privileged exec changed the container's capabilities")
	}
}

func TestNamespaceSpec(t *testing.T) {
	ns := func(s *oci.Spec, typ specs.LinuxNamespaceType) (specs.LinuxNamespace, bool) {
		for _, n := range s.Linux.Namespaces {
			if n.Type == typ {
				return n, true
			}
		}
		return specs.LinuxNamespace{}, false
	}
	def := applySpec(t, specOpts(saxc.CreateSpec{ID: "c", Path: "/bin/sh"}))
	if _, ok := ns(def, specs.CgroupNamespace); !ok {
		t.Fatal("no private cgroup namespace by default")
	}
	if _, ok := ns(def, specs.PIDNamespace); !ok {
		t.Fatal("no PID namespace by default")
	}
	var cg *specs.Mount
	for i, m := range def.Mounts {
		if m.Destination == "/sys/fs/cgroup" {
			cg = &def.Mounts[i]
		}
	}
	if cg == nil || cg.Type != "cgroup" || cg.Options[0] != "ro" {
		t.Fatalf("cgroup mount = %+v", cg)
	}
	host := applySpec(t, specOpts(saxc.CreateSpec{ID: "c", Path: "/bin/sh", HostPID: true, HostCgroupns: true}))
	if _, ok := ns(host, specs.PIDNamespace); ok {
		t.Fatal("--pid host kept a PID namespace")
	}
	if _, ok := ns(host, specs.CgroupNamespace); ok {
		t.Fatal("--cgroupns host kept a cgroup namespace")
	}
	if m := cgroupMount(saxc.CreateSpec{Privileged: true}); m.Options[0] != "rw" {
		t.Fatalf("privileged cgroup mount = %+v", m)
	}
}
