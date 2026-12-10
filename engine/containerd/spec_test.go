package containerd

import (
	"context"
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
	if len(own.Linux.Namespaces) != 2 {
		t.Fatalf("own network namespace dropped: %+v", own.Linux.Namespaces)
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
