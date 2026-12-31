package containers

import (
	"context"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/saxvm/plan"
)

func TestPodVM(t *testing.T) {
	m, rt := vmManager(t)
	ctx := context.Background()
	sb := create(t, m, "sb", container.Config{}, container.HostConfig{Isolation: "vm", IpcMode: "shareable"})
	if err := m.StartContainer(ctx, sb); err != nil {
		t.Fatal(err)
	}
	if got := rt.specs[sb].VMSandbox; got != sb {
		t.Fatalf("sandbox's VMSandbox %q", got)
	}
	// members join by name or ID; --ipc is optional, and must be the same
	for i, hc := range []container.HostConfig{
		{Isolation: "vm", NetworkMode: "container:sb", IpcMode: "container:sb"},
		{Isolation: "vm", NetworkMode: container.NetworkMode("container:" + sb)},
	} {
		id := create(t, m, "", container.Config{}, hc)
		s := rt.specs[id]
		if s.VMSandbox != sb || s.Runtime != "io.containerd.kata.v2" || s.HostNetwork {
			t.Errorf("member %d: %+v", i, s)
		}
	}
	plain := create(t, m, "plain", container.Config{}, container.HostConfig{})
	vm := create(t, m, "vm", container.Config{}, container.HostConfig{Isolation: "vm"})
	if rt.specs[plain].VMSandbox != "" || rt.specs[vm].VMSandbox != "" {
		t.Fatalf("not pods: %q %q", rt.specs[plain].VMSandbox, rt.specs[vm].VMSandbox)
	}
	for name, tc := range map[string]struct {
		hc   container.HostConfig
		want string
	}{
		"a VM of its own":   {container.HostConfig{Isolation: "vm", NetworkMode: "container:vm"}, "joins only a pod's VM"},
		"a runc container":  {container.HostConfig{Isolation: "vm", NetworkMode: "container:plain"}, "joins only a pod's VM"},
		"ipc only":          {container.HostConfig{Isolation: "vm", IpcMode: "container:sb"}, "joins its network"},
		"two sandboxes":     {container.HostConfig{Isolation: "vm", NetworkMode: "container:sb", IpcMode: "container:vm"}, "different containers"},
		"pid":               {container.HostConfig{Isolation: "vm", NetworkMode: "container:sb", PidMode: "container:sb"}, "--pid"},
		"runc into the pod": {container.HostConfig{NetworkMode: "container:sb"}, "its own VM"},
	} {
		if err := tryCreate(m, "", tc.hc); errs.Status(err) != 400 || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if err := tryCreate(m, "", container.HostConfig{Isolation: "vm", NetworkMode: "container:sb", IpcMode: "container:missing"}); errs.Status(err) != 404 {
		t.Errorf("missing ipc target: %v", err)
	}
}

func TestVMSandboxAnnotationIsSaxvms(t *testing.T) {
	if VMSandboxAnnotation != plan.SandboxAnnotation {
		t.Fatalf("%s != %s", VMSandboxAnnotation, plan.SandboxAnnotation)
	}
}

func TestVMSandboxOfBadRecord(t *testing.T) {
	m, _ := vmManager(t)
	// a record whose sandbox is gone names none
	r := Record{ID: "x", HostConfig: container.HostConfig{Runtime: "kata", NetworkMode: "container:gone"}}
	if got := m.vmSandbox(r); got != "" {
		t.Fatalf("%q", got)
	}
	r.HostConfig.Runtime = "runc"
	r.HostConfig.IpcMode = "shareable"
	if got := m.vmSandbox(r); got != "" {
		t.Fatalf("runc: %q", got)
	}
}
