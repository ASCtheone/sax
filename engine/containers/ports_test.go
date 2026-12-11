package containers

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/events"
	"github.com/asc/sax/engine/ports"
)

func freeTCP(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

func pm(bindings map[string][]network.PortBinding) network.PortMap {
	out := network.PortMap{}
	for k, v := range bindings {
		out[network.MustParsePort(k)] = v
	}
	return out
}

func TestPublishPorts(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	fixed := freeTCP(t)
	watch, stop := m.WatchPorts()
	defer stop()
	resp, err := m.CreateContainer(ctx, api.CreateOptions{Req: container.CreateRequest{
		Config: &container.Config{Image: "web"},
		HostConfig: &container.HostConfig{PublishAllPorts: true,
			PortBindings: pm(map[string][]network.PortBinding{"8080/tcp": {{HostPort: strconv.Itoa(int(fixed))}}})},
	}})
	if err != nil {
		t.Fatal(err)
	}
	id := resp.ID
	insp, _ := m.InspectContainer(ctx, id)
	if len(insp.Config.ExposedPorts) != 4 { // 80, 443, 53/udp from the image, 8080 from -p
		t.Fatalf("exposed = %v", insp.Config.ExposedPorts)
	}
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	<-watch
	insp, _ = m.InspectContainer(ctx, id)
	ports := insp.NetworkSettings.Ports
	got := ports[network.MustParsePort("8080/tcp")]
	if len(got) != 1 || got[0].HostPort != strconv.Itoa(int(fixed)) || got[0].HostIP.String() != "0.0.0.0" {
		t.Fatalf("8080 = %+v", got)
	}
	if len(ports[network.MustParsePort("80/tcp")]) != 1 || len(ports[network.MustParsePort("443/tcp")]) != 1 {
		t.Fatalf("-P = %+v", ports)
	}
	if b, ok := ports[network.MustParsePort("53/udp")]; !ok || b != nil {
		t.Fatalf("udp must be exposed, not published: %+v", ports)
	}
	snap := m.PublishedPorts()
	if len(snap) != 3 || snap[0].ContainerID != id {
		t.Fatalf("snapshot = %+v", snap)
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if len(list[0].Ports) != 4 {
		t.Fatalf("ps ports = %+v", list[0].Ports)
	}
	// a second container cannot take the same host port
	other := create(t, m, "", container.Config{}, container.HostConfig{
		PortBindings: pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: strconv.Itoa(int(fixed))}}})})
	if err := m.StartContainer(ctx, other); err == nil {
		t.Fatal("start with a taken port must fail")
	}
	if oi, _ := m.InspectContainer(ctx, other); oi.State.Running || len(oi.NetworkSettings.Networks["bridge"].IPAddress.AsSlice()) != 0 {
		t.Fatalf("failed start left state: %+v", oi.State)
	}
	// stop unpublishes
	rt.task(id).exit(0)
	eventually(t, func() bool { return len(m.PublishedPorts()) == 0 && !m.isRunning(id) })
	insp, _ = m.InspectContainer(ctx, id)
	if b := insp.NetworkSettings.Ports[network.MustParsePort("8080/tcp")]; b != nil {
		t.Fatalf("stopped ports = %+v", b)
	}
	if err := m.StartContainer(ctx, other); err != nil {
		t.Fatalf("port freed, start = %v", err)
	}
}

func TestPortConfigRules(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	p80 := pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: "8080"}}})
	resp, err := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "host", PortBindings: p80}, nil))
	if err != nil || len(resp.Warnings) != 1 || resp.Warnings[0] != hostModePortsWarning {
		t.Fatalf("host mode = %+v %v", resp, err)
	}
	if i, _ := m.InspectContainer(ctx, resp.ID); len(i.HostConfig.PortBindings) != 0 {
		t.Fatal("host mode kept bindings")
	}
	tgt := create(t, m, "tgt", container.Config{}, container.HostConfig{})
	for name, hc := range map[string]container.HostConfig{
		"container mode": {NetworkMode: container.NetworkMode("container:" + tgt), PortBindings: p80},
		"udp":            {PortBindings: pm(map[string][]network.PortBinding{"53/udp": {{}}})},
		"bad host port":  {PortBindings: pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: "x"}}})},
		"bad range":      {PortBindings: pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: "90-80"}}})},
	} {
		if _, err := m.CreateContainer(ctx, netReq(container.Config{}, hc, nil)); errs.Status(err) != 400 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHostPortRange(t *testing.T) {
	for _, c := range []struct {
		in     string
		lo, hi uint16
		bad    bool
	}{{"", 0, 0, false}, {"80", 80, 80, false}, {"8000-8010", 8000, 8010, false}, {"0", 0, 0, false}, {"0-5", 0, 0, true}, {"70000", 0, 0, true}, {"9-1", 0, 0, true}} {
		lo, hi, err := hostPortRange(c.in)
		if (err != nil) != c.bad || lo != c.lo || hi != c.hi {
			t.Errorf("%q = %d %d %v", c.in, lo, hi, err)
		}
	}
}

func TestPortConfigDockerQuirks(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	// host mode drops even udp bindings with the warning
	resp, err := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "host",
		PortBindings: pm(map[string][]network.PortBinding{"53/udp": {{HostPort: "53"}}})}, nil))
	if err != nil || len(resp.Warnings) != 1 {
		t.Fatalf("host mode udp = %+v %v", resp, err)
	}
	// HostPort "0" means any port
	id := create(t, m, "", container.Config{}, container.HostConfig{
		PortBindings: pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: "0"}}})})
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if snap := m.PublishedPorts(); len(snap) != 1 || snap[0].HostPort < ports.EphemeralLow {
		t.Fatalf("port 0 = %+v", snap)
	}
	rt.task(id).exit(0)
	eventually(t, func() bool { return len(m.PublishedPorts()) == 0 })
	insp, _ := m.InspectContainer(ctx, id)
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if len(insp.NetworkSettings.Ports) != 0 || len(list[0].Ports) != 0 {
		t.Fatalf("a stopped container shows ports: %+v %+v", insp.NetworkSettings.Ports, list[0].Ports)
	}
}

func TestPortSummaryKeepsProtocols(t *testing.T) {
	r := Record{Config: container.Config{ExposedPorts: network.PortSet{network.MustParsePort("53/tcp"): {}, network.MustParsePort("53/udp"): {}}},
		Ports: []ports.Mapping{{Proto: "tcp", HostIP: "0.0.0.0", HostPort: 5353, ContainerPort: 53}}}
	got := portSummary(r, true)
	if len(got) != 2 || got[0].Type != "tcp" || got[0].PublicPort != 5353 || got[1].Type != "udp" || got[1].PublicPort != 0 {
		t.Fatalf("summary = %+v", got)
	}
}

func TestPortsFollowNetworkChanges(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "app", IPAM: &network.IPAM{Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.40.0.0/24")}}}}); err != nil {
		t.Fatal(err)
	}
	fixed := freeTCP(t)
	id := create(t, m, "pw", container.Config{}, container.HostConfig{
		PortBindings: pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: strconv.Itoa(int(fixed))}}})})
	if err := m.NetworkConnect(ctx, "app", network.ConnectRequest{Container: id}); err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	target := func() string {
		snap := m.PublishedPorts()
		if len(snap) == 0 {
			return ""
		}
		return snap[0].Target
	}
	before := target()
	if err := m.NetworkDisconnect(ctx, "bridge", network.DisconnectRequest{Container: id}); err != nil {
		t.Fatal(err)
	}
	after := target()
	if before == "" || after == before || !strings.HasPrefix(after, "10.40.0.") {
		t.Fatalf("target %q -> %q", before, after)
	}
	if i, _ := m.InspectContainer(ctx, id); len(i.NetworkSettings.Ports[network.MustParsePort("80/tcp")]) != 1 {
		t.Fatalf("ports after disconnect = %+v", i.NetworkSettings.Ports)
	}
	if err := m.NetworkDisconnect(ctx, "app", network.DisconnectRequest{Container: id}); err != nil {
		t.Fatal(err)
	}
	if target() != "" {
		t.Fatal("ports kept without a network")
	}
	if i, _ := m.InspectContainer(ctx, id); len(i.NetworkSettings.Ports[network.MustParsePort("80/tcp")]) != 0 {
		t.Fatalf("ports without a network = %+v", i.NetworkSettings.Ports)
	}
	if err := m.NetworkConnect(ctx, "app", network.ConnectRequest{Container: id}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(target(), "10.40.0.") {
		t.Fatalf("reconnect target = %q", target())
	}
}

func TestRepublishAfterRestart(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := uint16(busy.Addr().(*net.TCPAddr).Port)
	freePort := freeTCP(t)
	rt := newFakeRuntime()
	running := func(id, name string, port uint16) {
		r := rec(id, name, time.Now())
		r.State = State{Status: container.StateRunning, Pid: 9, StartedAt: time.Now()}
		r.HostConfig.PortBindings = pm(map[string][]network.PortBinding{"80/tcp": {{HostPort: strconv.Itoa(int(port))}}})
		r.Networks = map[string]Endpoint{"bridge": {NetworkID: "x", IfName: "eth0", IP: netip.MustParsePrefix("172.17.0.9/16")}}
		r.Ports = []ports.Mapping{{ContainerID: id, Proto: "tcp", HostIP: "0.0.0.0", HostPort: port, ContainerPort: 80}}
		_ = s.Add(r)
		rt.reattach[id] = &fakeTask{pid: 9, exited: make(chan Exit, 1)}
	}
	okID, takenID := "5555"+id1[4:], "6666"+id1[4:]
	running(okID, "ok", freePort)
	running(takenID, "taken", busyPort)
	m := NewManager(context.Background(), Deps{Store: s, Runtime: rt, Networks: testNets(t), Ports: ports.NewWithListen(ports.Loopback), Volumes: testVols(t), Events: events.New()})
	t.Cleanup(func() { settle(m) })
	snap := m.PublishedPorts()
	if len(snap) != 1 || snap[0].ContainerID != okID || snap[0].HostPort != freePort {
		t.Fatalf("republished = %+v", snap)
	}
	if r, _ := s.Get(takenID); len(r.Ports) != 0 {
		t.Fatalf("an unrestorable port stays recorded: %+v", r.Ports)
	}
}
