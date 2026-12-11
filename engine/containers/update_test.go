package containers

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

func TestCreateResources(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	resp, err := m.CreateContainer(ctx, api.CreateOptions{Name: "lim", Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine"},
		HostConfig: &container.HostConfig{Resources: container.Resources{
			Memory: 64 << 20, NanoCPUs: 5e8, PidsLimit: ptr[int64](20), BlkioWeight: 300}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Warnings) != 1 || resp.Warnings[0] != "Your kernel does not support Block I/O weight or the cgroup is not mounted. Weight discarded." {
		t.Fatalf("warnings = %q", resp.Warnings)
	}
	r, _ := s.Get("lim")
	if r.HostConfig.MemorySwap != 128<<20 || r.HostConfig.BlkioWeight != 0 { // dockerd's default: twice the memory
		t.Fatalf("stored = %+v", r.HostConfig.Resources)
	}
	res := rt.specs[resp.ID].Resources
	if res == nil || *res.Memory.Limit != 64<<20 || *res.CPU.Quota != 50000 || *res.Pids.Limit != 20 {
		t.Fatalf("spec resources = %+v", res)
	}
	_, err = m.CreateContainer(ctx, api.CreateOptions{Name: "bad", Req: container.CreateRequest{
		Config: &container.Config{Image: "alpine"}, HostConfig: &container.HostConfig{Resources: container.Resources{Memory: 1 << 20}}}})
	if errs.Status(err) != 400 || err.Error() != "Minimum memory limit allowed is 6MB" {
		t.Fatalf("too little memory = %v", err)
	}
	if _, err := s.Get("bad"); !errs.IsNotFound(err) {
		t.Fatal("a refused create was stored")
	}
}

func TestUpdateContainer(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{}, container.HostConfig{Resources: container.Resources{Memory: 64 << 20}})
	_, live, cancel, _ := m.SubscribeEvents(map[string][]string{"event": {"update"}})
	defer cancel()

	// stopped: the record and the runtime's spec change
	resp, err := m.UpdateContainer(ctx, "web", container.UpdateConfig{Resources: container.Resources{Memory: 100 << 20, PidsLimit: ptr[int64](30)}})
	if err != nil || len(resp.Warnings) != 0 {
		t.Fatalf("update = %+v %v", resp, err)
	}
	r, _ := s.Get(id)
	if r.HostConfig.Memory != 100<<20 || *r.HostConfig.PidsLimit != 30 || r.HostConfig.MemorySwap != 128<<20 {
		t.Fatalf("record = %+v", r.HostConfig.Resources)
	}
	if u := rt.lastUpdate(id); u == nil || *u.Memory.Limit != 100<<20 || *u.Pids.Limit != 30 {
		t.Fatalf("runtime update = %+v", u)
	}
	// running too; the restart policy changes with it
	_ = m.StartContainer(ctx, "web")
	if _, err := m.UpdateContainer(ctx, "web", container.UpdateConfig{Resources: container.Resources{NanoCPUs: 1e9},
		RestartPolicy: container.RestartPolicy{Name: "unless-stopped"}}); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.Get(id); r.HostConfig.RestartPolicy.Name != "unless-stopped" || r.HostConfig.NanoCPUs != 1e9 {
		t.Fatalf("record = %+v", r.HostConfig)
	}
	if n := len(collect(live)); n != 2 {
		t.Fatalf("update events = %d", n)
	}
	cases := []struct {
		upd    container.UpdateConfig
		status int
		msg    string
	}{
		{container.UpdateConfig{Resources: container.Resources{Memory: 1 << 20}}, 400, "Minimum memory limit allowed is 6MB"},
		{container.UpdateConfig{Resources: container.Resources{Memory: 500 << 20}}, 409,
			"Cannot update container " + id + ": Memory limit should be smaller than already set memoryswap limit, update the memoryswap at the same time"},
		{container.UpdateConfig{Resources: container.Resources{CPUQuota: 50000}}, 409,
			"Cannot update container " + id + ": Conflicting options: CPU Quota cannot be updated as NanoCPUs has already been set"},
		{container.UpdateConfig{RestartPolicy: container.RestartPolicy{Name: "sometimes"}}, 400, ""},
	}
	for _, c := range cases {
		_, err := m.UpdateContainer(ctx, "web", c.upd)
		if errs.Status(err) != c.status || (c.msg != "" && err.Error() != c.msg) {
			t.Errorf("%+v = %v", c.upd, err)
		}
	}
	if _, err := m.UpdateContainer(ctx, "ghost", container.UpdateConfig{}); !errs.IsNotFound(err) {
		t.Fatalf("missing = %v", err)
	}
	// a runtime failure keeps the old configuration
	rt.mu.Lock()
	rt.updateErr = errors.New("cgroup write failed")
	rt.mu.Unlock()
	if _, err := m.UpdateContainer(ctx, "web", container.UpdateConfig{Resources: container.Resources{PidsLimit: ptr[int64](99)}}); errs.Status(err) != 500 {
		t.Fatalf("runtime failure = %v", err)
	}
	if r, _ = s.Get(id); *r.HostConfig.PidsLimit != 30 {
		t.Fatalf("record after failure = %+v", r.HostConfig.Resources)
	}
}

func TestUpdateAutoRemove(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	create(t, m, "tmp", container.Config{}, container.HostConfig{AutoRemove: true, Mounts: []mount.Mount{}})
	_, err := m.UpdateContainer(context.Background(), "tmp", container.UpdateConfig{RestartPolicy: container.RestartPolicy{Name: "always"}})
	if errs.Status(err) != 409 {
		t.Fatalf("restart with --rm = %v", err)
	}
}

func (f *fakeRuntime) UpdateResources(_ context.Context, id string, res *specs.LinuxResources) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	if f.updates == nil {
		f.updates = map[string]*specs.LinuxResources{}
	}
	f.updates[id] = res
	return nil
}

func (f *fakeRuntime) lastUpdate(id string) *specs.LinuxResources {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.updates[id]
}

// A record that cannot be saved undoes the runtime update, lifting the
// limits the container did not have before.
func TestUpdateRollback(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes through a read-only dir")
	}
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	id := create(t, m, "free", container.Config{}, container.HostConfig{})
	dir := s.Dir(id)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := m.UpdateContainer(context.Background(), "free", container.UpdateConfig{Resources: container.Resources{
		Memory: 64 << 20, MemorySwap: 128 << 20, NanoCPUs: 5e8, PidsLimit: ptr[int64](10), CPUShares: 512, CpusetCpus: "0"}})
	if err == nil {
		t.Fatal("update saved into a read-only dir")
	}
	u := rt.lastUpdate(id)
	if u == nil || *u.Memory.Limit != -1 || *u.Memory.Swap != -1 || *u.CPU.Quota != -1 || *u.Pids.Limit != -1 ||
		*u.CPU.Shares != 1024 || u.CPU.Cpus != machineCgroupsAll().Cpus {
		t.Fatalf("rollback = %+v", u)
	}
	if r, _ := s.Get(id); r.HostConfig.Memory != 0 {
		t.Fatalf("record = %+v", r.HostConfig.Resources)
	}
}

func machineCgroupsAll() Cgroups { return cgroupsOr(nil) }
