package containers

import (
	"context"
	"strconv"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// startWeb creates and starts a container, publishing 80 on port when
// port is set.
func startWeb(t *testing.T, m *Manager, name string, port uint16) string {
	t.Helper()
	ctx := context.Background()
	hc := &container.HostConfig{}
	if port != 0 {
		hc.PortBindings = pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: strconv.Itoa(int(port))}}})
	}
	resp, err := m.CreateContainer(ctx, api.CreateOptions{Name: name, Req: container.CreateRequest{
		Config: &container.Config{Image: "web"}, HostConfig: hc}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, resp.ID); err != nil {
		t.Fatal(err)
	}
	return resp.ID
}

func TestTakeoverPorts(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	port := freeTCP(t)
	old := startWeb(t, m, "web-1", port)
	next := startWeb(t, m, "web-1-next", 0)

	ms, err := m.TakeoverPorts(ctx, next, old)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].ContainerID != next || ms[0].HostPort != port {
		t.Fatalf("mappings %+v", ms)
	}
	ni, _ := m.InspectContainer(ctx, next)
	if got := ni.NetworkSettings.Ports[network.MustParsePort("80/tcp")]; len(got) != 1 || got[0].HostPort != strconv.Itoa(int(port)) {
		t.Fatalf("new container's ports %+v", ni.NetworkSettings.Ports)
	}
	if b := ni.HostConfig.PortBindings[network.MustParsePort("80/tcp")]; len(b) != 1 {
		t.Fatalf("new container's bindings %+v", ni.HostConfig.PortBindings)
	}
	oi, _ := m.InspectContainer(ctx, old)
	if len(oi.HostConfig.PortBindings) != 0 {
		t.Fatalf("old container kept bindings %+v", oi.HostConfig.PortBindings)
	}
	// Stopping the old container leaves the new one's ports alone.
	if err := m.StopContainer(ctx, old, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if snap := m.PublishedPorts(); len(snap) != 1 || snap[0].ContainerID != next {
		t.Fatalf("after stopping old: %+v", snap)
	}
	// Restarting the new one publishes the same port again.
	if err := m.StopContainer(ctx, next, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, next); err != nil {
		t.Fatal(err)
	}
	if snap := m.PublishedPorts(); len(snap) != 1 || snap[0].HostPort != port {
		t.Fatalf("after restarting new: %+v", snap)
	}
}

func TestTakeoverPortsRefuses(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	a := startWeb(t, m, "a", freeTCP(t))
	b := startWeb(t, m, "b", freeTCP(t))
	plain := startWeb(t, m, "plain", 0)
	other := startWeb(t, m, "other", 0)
	stopped := startWeb(t, m, "stopped", 0)
	if err := m.StopContainer(ctx, stopped, api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		ref, old string
		conflict bool
	}{
		{"itself", a, a, false},
		{"missing", "nope", a, false},
		{"target publishes", b, a, true},
		{"source publishes nothing", other, plain, true},
		{"target stopped", stopped, a, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.TakeoverPorts(ctx, tc.ref, tc.old)
			if err == nil {
				t.Fatal("took over")
			}
			if tc.conflict && !errs.IsConflict(err) {
				t.Fatalf("err %v, want a conflict", err)
			}
		})
	}
}
