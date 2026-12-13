package containers

import (
	"context"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// vmManager is a test manager whose engine has kata as its VM runtime.
func vmManager(t *testing.T) (*Manager, *fakeRuntime) {
	t.Helper()
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	rts := DefaultRuntimes()
	if err := rts.Add("kata", "io.containerd.kata.v2"); err != nil {
		t.Fatal(err)
	}
	if err := rts.SetVM("kata"); err != nil {
		t.Fatal(err)
	}
	m.runtimes = rts
	return m, rt
}

func tryCreate(m *Manager, name string, hc container.HostConfig) error {
	cfg := container.Config{Image: "alpine"}
	_, err := m.CreateContainer(context.Background(), api.CreateOptions{Name: name, Req: container.CreateRequest{Config: &cfg, HostConfig: &hc}})
	return err
}

func TestVMCreateSpec(t *testing.T) {
	m, rt := vmManager(t)
	ctx := context.Background()
	vm := create(t, m, "vm", container.Config{}, container.HostConfig{Isolation: "vm"})
	plain := create(t, m, "plain", container.Config{}, container.HostConfig{})
	if rt.specs[vm].Runtime != "io.containerd.kata.v2" || rt.specs[plain].Runtime != "io.containerd.runc.v2" {
		t.Fatalf("shims: vm %q plain %q", rt.specs[vm].Runtime, rt.specs[plain].Runtime)
	}
	ins, _ := m.InspectContainer(ctx, vm)
	if ins.HostConfig.Runtime != "kata" || ins.HostConfig.Isolation != "vm" {
		t.Fatalf("inspect: %s %s", ins.HostConfig.Runtime, ins.HostConfig.Isolation)
	}
}

// --network <the host network's ID> becomes "host" in netConfig: the VM
// check must see that, never fall back to runc on the host network.
func TestVMHostNetworkByID(t *testing.T) {
	m, rt := vmManager(t)
	host, err := m.nets.Get("host")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{host.ID, host.ID[:12], "host"} {
		err := tryCreate(m, "", container.HostConfig{Isolation: "vm", NetworkMode: container.NetworkMode(ref)})
		if errs.Status(err) != 400 || !strings.Contains(err.Error(), "network host") {
			t.Errorf("--network %s: %v", ref, err)
		}
	}
	for id, s := range rt.specs {
		if s.HostNetwork {
			t.Fatalf("a container %s was made on the host network", id)
		}
	}
}

func TestVMNamespaceJoins(t *testing.T) {
	m, _ := vmManager(t)
	ctx := context.Background()
	vm := create(t, m, "vm", container.Config{}, container.HostConfig{Isolation: "vm"})
	if err := m.StartContainer(ctx, vm); err != nil {
		t.Fatal(err)
	}
	for _, hc := range []container.HostConfig{
		{PidMode: "container:vm"},
		{NetworkMode: "container:vm"},
		{IpcMode: "container:vm"},
		{PidMode: container.PidMode("container:" + vm)},
	} {
		err := tryCreate(m, "", hc)
		if errs.Status(err) != 400 || !strings.Contains(err.Error(), "its own VM") {
			t.Errorf("%+v: %v", hc, err)
		}
	}
	// a VM container joining anything is refused by the VM rules
	plain := create(t, m, "plain", container.Config{}, container.HostConfig{})
	if err := tryCreate(m, "", container.HostConfig{Isolation: "vm", NetworkMode: "container:plain"}); errs.Status(err) != 400 {
		t.Fatalf("vm joining a netns: %v", err)
	}
	_ = plain
}

// a PID join is checked again at start: the target may have been
// recreated as a VM container under the same name since
func TestVMJoinPIDAtStart(t *testing.T) {
	m, _ := vmManager(t)
	ctx := context.Background()
	target := create(t, m, "t", container.Config{}, container.HostConfig{})
	joiner := create(t, m, "j", container.Config{}, container.HostConfig{PidMode: "container:t"})
	if err := m.RemoveContainer(ctx, target, api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	vm := create(t, m, "t", container.Config{}, container.HostConfig{Isolation: "vm"})
	if err := m.StartContainer(ctx, vm); err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, joiner); errs.Status(err) != 400 || !strings.Contains(err.Error(), "its own VM") {
		t.Fatalf("start joining a VM's PIDs: %v", err)
	}
}

func TestVMRunningRefusals(t *testing.T) {
	m, _ := vmManager(t)
	ctx := context.Background()
	vm := create(t, m, "vm", container.Config{}, container.HostConfig{Isolation: "vm"})
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "other"}); err != nil {
		t.Fatal(err)
	}
	// stopped: networks may change, they are attached at start
	if err := m.NetworkConnect(ctx, "other", network.ConnectRequest{Container: "vm"}); err != nil {
		t.Fatalf("connect stopped: %v", err)
	}
	if err := m.StartContainer(ctx, vm); err != nil {
		t.Fatal(err)
	}
	if err := m.NetworkDisconnect(ctx, "other", network.DisconnectRequest{Container: "vm"}); errs.Status(err) != 409 {
		t.Fatalf("disconnect running vm: %v", err)
	}
	if _, err := m.ContainerTop(ctx, vm, ""); errs.Status(err) != 409 || !strings.Contains(err.Error(), "exec ps") {
		t.Fatalf("top: %v", err)
	}
}

// a kata container on an engine that later lost kata: create fails
// closed, inspect of an old record shows runc
func TestVMRuntimeMissing(t *testing.T) {
	m, rt := vmManager(t)
	ctx := context.Background()
	old := create(t, m, "old", container.Config{}, container.HostConfig{})
	r, _ := m.store.Get(old)
	r.HostConfig.Runtime = "kata"
	m.runtimes = DefaultRuntimes()
	if _, err := m.createSpec(r); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("createSpec without the runtime: %v", err)
	}
	r.HostConfig.Runtime = ""
	if s, err := m.createSpec(r); err != nil || s.Runtime != "io.containerd.runc.v2" {
		t.Fatalf("old record: %q %v", s.Runtime, err)
	}
	_ = rt
	if _, err := m.store.Update(old, func(r Record) Record { r.HostConfig.Runtime = ""; return r }); err != nil {
		t.Fatal(err)
	}
	if ins, _ := m.InspectContainer(ctx, old); ins.HostConfig.Runtime != "runc" {
		t.Fatalf("old record's runtime = %q", ins.HostConfig.Runtime)
	}
}
