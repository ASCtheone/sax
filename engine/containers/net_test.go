package containers

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/networks"
)

// netCNI hands out addresses from the conflist's subnet.
type netCNI struct {
	mu   sync.Mutex
	next map[string]byte
	live map[string]bool // containerID/ifname
	fail string          // ifname that fails
}

func (f *netCNI) Add(_ context.Context, conf []byte, rc networks.RuntimeConf) (networks.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rc.IfName == f.fail {
		return networks.Result{}, errors.New("cni boom")
	}
	if rc.IfName == "lo" {
		return networks.Result{}, nil
	}
	var c struct {
		Plugins []struct {
			IPAM struct {
				Ranges [][]struct{ Subnet, Gateway string }
			}
		}
	}
	_ = json.Unmarshal(conf, &c)
	r := c.Plugins[0].IPAM.Ranges[0][0]
	sub := netip.MustParsePrefix(r.Subnet)
	ip := rc.IP
	if !ip.IsValid() {
		f.next[r.Subnet]++
		a := sub.Addr().As4()
		a[3] = 1 + f.next[r.Subnet]
		ip = netip.PrefixFrom(netip.AddrFrom4(a), sub.Bits())
	}
	f.live[rc.ContainerID+"/"+rc.IfName] = true
	return networks.Result{IP: ip, Gateway: netip.MustParseAddr(r.Gateway), MAC: "02:42:0a:00:00:02"}, nil
}

func (f *netCNI) Del(_ context.Context, _ []byte, rc networks.RuntimeConf) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.live, rc.ContainerID+"/"+rc.IfName)
	return nil
}

func (f *netCNI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.live)
}

type netNS struct {
	mu  sync.Mutex
	set map[string]bool
}

func (n *netNS) Create(p string) error { n.mu.Lock(); defer n.mu.Unlock(); n.set[p] = true; return nil }
func (n *netNS) Remove(p string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.set, p)
	return nil
}
func (n *netNS) count() int { n.mu.Lock(); defer n.mu.Unlock(); return len(n.set) }

var lastCNI *netCNI
var lastNS *netNS

func testNets(t *testing.T) *networks.Manager {
	t.Helper()
	lastCNI = &netCNI{next: map[string]byte{}, live: map[string]bool{}}
	lastNS = &netNS{set: map[string]bool{}}
	n, err := networks.New(networks.Options{Dir: t.TempDir(), NetNSDir: "/run/sax/netns", CNIDir: "/run/sax/cni",
		CNI: lastCNI, NS: lastNS, HostResolvConf: []byte("nameserver 192.168.64.1\n"),
		HostPrefixes: func() []netip.Prefix { return nil }, DNSPort: "0"})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func netReq(cfg container.Config, hc container.HostConfig, eps map[string]*network.EndpointSettings) api.CreateOptions {
	if cfg.Image == "" {
		cfg.Image = "alpine"
	}
	return api.CreateOptions{Req: container.CreateRequest{Config: &cfg, HostConfig: &hc, NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: eps}}}
}

func TestBridgeNetworkingAndDNS(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	cni, ns := lastCNI, lastNS
	ctx := context.Background()
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "app", IPAM: &network.IPAM{Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.30.0.0/24")}}}}); err != nil {
		t.Fatal(err)
	}
	web, err := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "app"},
		map[string]*network.EndpointSettings{"app": {Aliases: []string{"www"}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("10.30.0.50")}}}))
	if err != nil {
		t.Fatal(err)
	}
	spec := rt.specs[web.ID]
	if spec.HostNetwork || spec.NetNS != "/run/sax/netns/"+web.ID || !strings.HasSuffix(spec.HostsFile, "/hosts") {
		t.Fatalf("spec = %+v", spec)
	}
	if err := m.StartContainer(ctx, web.ID); err != nil {
		t.Fatal(err)
	}
	insp, _ := m.InspectContainer(ctx, web.ID)
	ep := insp.NetworkSettings.Networks["app"]
	if ep == nil || ep.IPAddress.String() != "10.30.0.50" || ep.IPPrefixLen != 24 || ep.Gateway.String() != "10.30.0.1" ||
		len(ep.DNSNames) != 3 || ep.MacAddress.String() != "02:42:0a:00:00:02" || insp.NetworkSettings.SandboxKey == "" {
		t.Fatalf("endpoint = %+v", ep)
	}
	hosts, _ := os.ReadFile(spec.HostsFile)
	resolv, _ := os.ReadFile(spec.ResolvFile)
	if !strings.Contains(string(hosts), "10.30.0.50\t"+insp.Config.Hostname) || !strings.HasPrefix(string(resolv), "nameserver 10.30.0.1\n") {
		t.Fatalf("hosts=%q resolv=%q", hosts, resolv)
	}
	// a second container on app and the default bridge
	db := create(t, m, "db", container.Config{}, container.HostConfig{})
	if err := m.NetworkConnect(ctx, "app", network.ConnectRequest{Container: "db"}); err != nil {
		t.Fatal(err)
	}
	// bridge first, app connected later (testcontainers' order): still the embedded DNS
	if err := m.StartContainer(ctx, db); err != nil {
		t.Fatal(err)
	}
	if resolv, _ := os.ReadFile(rt.specs[db].ResolvFile); !strings.HasPrefix(string(resolv), "nameserver 10.30.0.1\n") {
		t.Fatalf("db resolv=%q", resolv)
	}
	if err := m.NetworkConnect(ctx, "app", network.ConnectRequest{Container: "db"}); errs.Status(err) != 403 {
		t.Fatalf("double connect = %v", err)
	}
	_ = m.StartContainer(ctx, db)
	dbi, _ := m.InspectContainer(ctx, db)
	dbIP := dbi.NetworkSettings.Networks["app"].IPAddress
	if dbi.NetworkSettings.Networks["bridge"].IPAddress.String() != "172.17.0.2" || !dbIP.IsValid() {
		t.Fatalf("db networks = %+v", dbi.NetworkSettings.Networks)
	}
	appNet, _ := m.NetworkInspect(ctx, "app")
	if len(appNet.Containers) != 2 || appNet.Containers[web.ID].IPv4Address.String() != "10.30.0.50/24" {
		t.Fatalf("network members = %+v", appNet.Containers)
	}
	// DNS: by name, alias and short ID, scoped to shared networks
	webIP := netip.MustParseAddr("10.30.0.50")
	cases := []struct {
		net  string
		src  netip.Addr
		name string
		want string
	}{
		{appNet.ID, webIP, "db", dbIP.String()},
		{appNet.ID, webIP, "WWW", "10.30.0.50"},
		{appNet.ID, webIP, web.ID[:12], "10.30.0.50"},
		{appNet.ID, webIP, "nope", ""},
	}
	for _, c := range cases {
		got, ok := m.resolveName(c.net, c.src, c.name)
		if (c.want == "") == ok || (ok && got[0].String() != c.want) {
			t.Errorf("resolve %s = %v %v, want %s", c.name, got, ok, c.want)
		}
	}
	br, _ := m.nets.Get("bridge")
	if _, ok := m.resolveName(br.ID, netip.MustParseAddr("172.17.0.2"), "web"); ok {
		t.Error("web is not on the default bridge")
	}
	// the asker's other networks count too: db asks on bridge for web (on app)
	if got, ok := m.resolveName(br.ID, netip.MustParseAddr("172.17.0.2"), insp.Name[1:]); !ok || got[0] != webIP {
		t.Errorf("cross-network lookup = %v %v", got, ok)
	}
	if err := m.NetworkRemove(ctx, "app"); errs.Status(err) != 403 {
		t.Fatalf("rm network in use = %v", err)
	}
	// live disconnect, stop releases everything
	if err := m.NetworkDisconnect(ctx, "app", network.DisconnectRequest{Container: "db"}); err != nil {
		t.Fatal(err)
	}
	if err := m.NetworkDisconnect(ctx, "app", network.DisconnectRequest{Container: "db"}); errs.Status(err) != 403 {
		t.Fatalf("disconnect twice = %v", err)
	}
	_ = m.KillContainer(ctx, web.ID, "")
	_ = m.KillContainer(ctx, db, "")
	eventually(t, func() bool { return cni.count() == 0 && ns.count() == 0 })
	stopped, _ := m.InspectContainer(ctx, web.ID)
	if e := stopped.NetworkSettings.Networks["app"]; e == nil || e.IPAddress.IsValid() || e.IPAMConfig.IPv4Address.String() != "10.30.0.50" {
		t.Fatalf("stopped endpoint = %+v", e)
	}
	if err := m.NetworkRemove(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, web.ID); !errs.IsNotFound(err) {
		t.Fatalf("start with a removed network = %v", err)
	}
	if ns.count() != 0 {
		t.Fatal("failed start left a sandbox")
	}
}

func TestNetworkModes(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	host := create(t, m, "h", container.Config{}, container.HostConfig{NetworkMode: "host"})
	if s := rt.specs[host]; !s.HostNetwork || s.HostsFile != "" {
		t.Fatalf("host spec = %+v", s)
	}
	none := create(t, m, "n", container.Config{}, container.HostConfig{NetworkMode: "none"})
	_ = m.StartContainer(ctx, none)
	ni, _ := m.InspectContainer(ctx, none)
	if _, ok := ni.NetworkSettings.Networks["none"]; !ok || lastCNI.count() != 0 || lastNS.count() != 1 {
		t.Fatalf("none = %+v cni=%d", ni.NetworkSettings.Networks, lastCNI.count())
	}
	if err := m.NetworkConnect(ctx, "bridge", network.ConnectRequest{Container: "n"}); errs.Status(err) != 403 {
		t.Fatalf("connect none container = %v", err)
	}
	if err := m.NetworkConnect(ctx, "bridge", network.ConnectRequest{Container: "h"}); errs.Status(err) != 403 {
		t.Fatalf("connect host container = %v", err)
	}
	if err := m.NetworkDisconnect(ctx, "host", network.DisconnectRequest{Container: "h"}); errs.Status(err) != 403 {
		t.Fatalf("disconnect host = %v", err)
	}
	web := create(t, m, "web", container.Config{Hostname: "webhost"}, container.HostConfig{})
	side := create(t, m, "side", container.Config{}, container.HostConfig{NetworkMode: "container:web"})
	sr, _ := m.store.Get(side)
	if sr.HostConfig.NetworkMode != container.NetworkMode("container:"+web) || sr.Config.Hostname != "webhost" {
		t.Fatalf("container mode = %s %s", sr.HostConfig.NetworkMode, sr.Config.Hostname)
	}
	if s := rt.specs[side]; s.NetNS != "/run/sax/netns/"+web || !strings.Contains(s.HostsFile, web) {
		t.Fatalf("container-mode spec = %+v", s)
	}
	if err := m.StartContainer(ctx, side); errs.Status(err) != 409 {
		t.Fatalf("start with stopped target = %v", err)
	}
	_ = m.StartContainer(ctx, web)
	if err := m.StartContainer(ctx, side); err != nil {
		t.Fatal(err)
	}
	if si, _ := m.InspectContainer(ctx, side); si.NetworkSettings.SandboxKey != "/run/sax/netns/"+web {
		t.Fatalf("sandbox key = %s", si.NetworkSettings.SandboxKey)
	}
	onHost := create(t, m, "", container.Config{}, container.HostConfig{NetworkMode: "container:h"})
	if !rt.specs[onHost].HostNetwork {
		t.Fatal("joining a host-network container is the host network")
	}

	bad := []struct {
		cfg container.Config
		hc  container.HostConfig
		eps map[string]*network.EndpointSettings
		st  int
	}{
		{container.Config{}, container.HostConfig{NetworkMode: "container:nope"}, nil, 404},
		{container.Config{Hostname: "x"}, container.HostConfig{NetworkMode: "container:web"}, nil, 400},
		{container.Config{}, container.HostConfig{NetworkMode: "container:web"}, map[string]*network.EndpointSettings{"bridge": {}}, 400},
		{container.Config{}, container.HostConfig{NetworkMode: "host"}, map[string]*network.EndpointSettings{"bridge": {}}, 400},
		{container.Config{}, container.HostConfig{}, map[string]*network.EndpointSettings{"bridge": {Aliases: []string{"a"}}}, 400},
		{container.Config{}, container.HostConfig{}, map[string]*network.EndpointSettings{"bridge": {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("172.17.0.9")}}}, 400},
		{container.Config{}, container.HostConfig{}, map[string]*network.EndpointSettings{"none": {}}, 400},
	}
	for i, b := range bad {
		if _, err := m.CreateContainer(ctx, netReq(b.cfg, b.hc, b.eps)); errs.Status(err) != b.st {
			t.Errorf("case %d: create = %v, want %d", i, err, b.st)
		}
	}
	// a static IP outside the subnet
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "fixed", IPAM: &network.IPAM{Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.40.0.0/24")}}}})
	out := map[string]*network.EndpointSettings{"fixed": {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("10.41.0.5")}}}
	if _, err := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "fixed"}, out)); errs.Status(err) != 400 {
		t.Fatalf("ip outside subnet = %v", err)
	}
}

func TestNetworkAttachFailureCleansUp(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "app"})
	id, _ := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "app"}, map[string]*network.EndpointSettings{"bridge": {}}))
	lastCNI.fail = "eth1"
	if err := m.StartContainer(ctx, id.ID); err == nil {
		t.Fatal("start should fail")
	}
	if lastCNI.count() != 0 || lastNS.count() != 0 {
		t.Fatalf("leftovers: cni=%d ns=%d", lastCNI.count(), lastNS.count())
	}
	lastCNI.fail = ""
	rt.startErr = errors.New("runtime boom")
	if err := m.StartContainer(ctx, id.ID); err == nil {
		t.Fatal("start should fail")
	}
	if lastCNI.count() != 0 || lastNS.count() != 0 {
		t.Fatalf("leftovers after runtime failure: cni=%d ns=%d", lastCNI.count(), lastNS.count())
	}
}

func TestNetworkListPrune(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "used", Labels: map[string]string{"env": "dev"}})
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "idle", Labels: map[string]string{"env": "prod"}})
	id := create(t, m, "c", container.Config{}, container.HostConfig{NetworkMode: "used"})
	_ = m.StartContainer(ctx, id)
	names := func(f map[string][]string) string {
		list, err := m.NetworkList(ctx, f)
		if err != nil {
			return "error: " + err.Error()
		}
		var out []string
		for _, n := range list {
			out = append(out, n.Name)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		f    map[string][]string
		want string
	}{
		{nil, "bridge,host,idle,none,used"},
		{map[string][]string{"type": {"custom"}}, "idle,used"},
		{map[string][]string{"type": {"builtin"}}, "bridge,host,none"},
		{map[string][]string{"name": {"us"}}, "used"},
		{map[string][]string{"label": {"env=prod"}}, "idle"},
		{map[string][]string{"driver": {"host"}}, "host"},
		{map[string][]string{"dangling": {"true"}}, "idle"},
		{map[string][]string{"until": {"1h"}}, ""},
	}
	for _, c := range cases {
		if got := names(c.f); got != c.want {
			t.Errorf("list %v = %q, want %q", c.f, got, c.want)
		}
	}
	if _, err := m.NetworkList(ctx, map[string][]string{"bogus": {"x"}}); errs.Status(err) != 400 {
		t.Fatal("bad filter")
	}
	if _, err := m.NetworkList(ctx, map[string][]string{"until": {"later"}}); err != nil {
		t.Fatal("until parse errors only filter out")
	}
	rep, err := m.NetworkPrune(ctx, nil)
	if err != nil || strings.Join(rep.NetworksDeleted, ",") != "idle" {
		t.Fatalf("prune = %+v %v", rep, err)
	}
	if _, err := m.NetworkPrune(ctx, map[string][]string{"dangling": {"x"}}); errs.Status(err) != 400 {
		t.Fatal("bad prune filter")
	}
	if err := m.NetworkRemove(ctx, "bridge"); errs.Status(err) != 403 {
		t.Fatalf("rm bridge = %v", err)
	}
	if err := m.NetworkRemove(ctx, "ghost"); !errs.IsNotFound(err) {
		t.Fatal("rm missing")
	}
	if _, err := m.NetworkInspect(ctx, "ghost"); !errs.IsNotFound(err) {
		t.Fatal("inspect missing")
	}
	if err := m.NetworkConnect(ctx, "ghost", network.ConnectRequest{Container: "c"}); !errs.IsNotFound(err) {
		t.Fatal("connect missing network")
	}
	if err := m.NetworkConnect(ctx, "used", network.ConnectRequest{Container: "ghost"}); !errs.IsNotFound(err) {
		t.Fatal("connect missing container")
	}
	if err := m.NetworkDisconnect(ctx, "ghost", network.DisconnectRequest{Container: "c"}); !errs.IsNotFound(err) {
		t.Fatal("disconnect missing network")
	}
	if insp, _ := m.NetworkInspect(ctx, "host"); insp.IPAM.Config == nil || insp.Scope != "local" {
		t.Fatalf("host inspect = %+v", insp)
	}
}

// The CLI keys the default network "default"; unknown networks are only
// an error at start (Docker's order, so the CLI does not pull first).
func TestNetworkResolvedAtStart(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	def, err := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "default"}, map[string]*network.EndpointSettings{"default": {}}))
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := m.store.Get(def.ID); len(r.Networks) != 1 || r.Networks["bridge"].NetworkID == "" || r.HostConfig.NetworkMode != "bridge" {
		t.Fatalf("default = %+v %s", r.Networks, r.HostConfig.NetworkMode)
	}
	late, err := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "later"},
		map[string]*network.EndpointSettings{"later": {Aliases: []string{"x"}}, "ghost": {}}))
	if err != nil {
		t.Fatalf("create with unknown networks = %v", err)
	}
	if err := m.StartContainer(ctx, late.ID); !errs.IsNotFound(err) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("start with unknown network = %v", err)
	}
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "later"})
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "ghost"})
	if err := m.StartContainer(ctx, late.ID); err != nil {
		t.Fatal(err)
	}
	insp, _ := m.InspectContainer(ctx, late.ID)
	if e := insp.NetworkSettings.Networks["later"]; e == nil || !e.IPAddress.IsValid() || e.NetworkID == "" || e.Aliases[0] != "x" {
		t.Fatalf("late endpoint = %+v", e)
	}
	if _, ok := insp.NetworkSettings.Networks["ghost"]; !ok {
		t.Fatal("ghost endpoint missing")
	}
	// a pending static IP is validated when the network appears
	bad, _ := m.CreateContainer(ctx, netReq(container.Config{}, container.HostConfig{NetworkMode: "later2"},
		map[string]*network.EndpointSettings{"later2": {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("10.1.1.1")}}}))
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "later2"})
	if err := m.StartContainer(ctx, bad.ID); errs.Status(err) != 400 {
		t.Fatalf("pending static IP on auto subnet = %v", err)
	}
}

// docker run --rm --network nope: the failed start must remove it.
func TestUnknownNetworkAutoRemoves(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{}, container.HostConfig{NetworkMode: "nope", AutoRemove: true})
	ch, _ := m.WaitContainer(ctx, id, container.WaitConditionNextExit)
	if err := m.StartContainer(ctx, id); !errs.IsNotFound(err) {
		t.Fatalf("start = %v", err)
	}
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("waiter not woken")
	}
	eventually(t, func() bool { _, err := m.store.Get(id); return errs.IsNotFound(err) })
}

func TestDNSNamesDeduped(t *testing.T) {
	r := Record{ID: strings.Repeat("a", 64), Name: "p-db-1"}
	if got := strings.Join(dnsNames(r, Endpoint{Aliases: []string{"p-db-1", "db"}}), ","); got != "p-db-1,db,aaaaaaaaaaaa" {
		t.Fatalf("dnsNames = %s", got)
	}
}

func TestNetworkFixes(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	resp, _ := m.NetworkCreate(ctx, network.CreateRequest{Name: "app"})
	// --network <ID> is stored by name, so the primary network is eth0
	id := create(t, m, "web", container.Config{}, container.HostConfig{NetworkMode: container.NetworkMode(resp.ID[:10])})
	if r, _ := m.store.Get(id); r.HostConfig.NetworkMode != "app" || netOrder(r)[0] != "app" {
		t.Fatalf("mode = %s", r.HostConfig.NetworkMode)
	}
	_ = m.StartContainer(ctx, id)
	files := m.filesOf(id)
	// connect/disconnect on a running container rewrite /etc files
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "two"})
	if err := m.NetworkConnect(ctx, "two", network.ConnectRequest{Container: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := m.NetworkDisconnect(ctx, "app", network.DisconnectRequest{Container: "web"}); err != nil {
		t.Fatal(err)
	}
	hosts, _ := os.ReadFile(files.Hosts)
	if strings.Contains(string(hosts), "172.18.0.") {
		t.Fatalf("hosts still has the old address: %q", hosts)
	}
	// connecting while the task is exiting records the network unattached
	m.mu.Lock()
	m.tasks[id].exiting = true
	m.mu.Unlock()
	_, _ = m.NetworkCreate(ctx, network.CreateRequest{Name: "late"})
	if err := m.NetworkConnect(ctx, "late", network.ConnectRequest{Container: "web"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := m.store.Get(id); r.Networks["late"].attached() {
		t.Fatal("an exiting container must not get a new interface")
	}
	if ev := m.exitingEvent(id); ev == nil {
		t.Fatal("exiting event")
	}
	// a start during teardown waits for the exit instead of answering 304
	started := make(chan error, 1)
	go func() { started <- m.StartContainer(ctx, id) }()
	select {
	case err := <-started:
		t.Fatalf("start did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	rt.task(id).exit(0)
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("start never ran")
	}
	if !m.isRunning(id) {
		t.Fatal("container should run again")
	}
}
