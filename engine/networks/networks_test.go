package networks

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	types100 "github.com/containernetworking/cni/pkg/types/100"
	"github.com/miekg/dns"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
)

type fakeCNI struct {
	mu    sync.Mutex
	adds  []RuntimeConf
	dels  []RuntimeConf
	confs [][]byte
	fail  error
	next  byte
}

func (f *fakeCNI) Add(_ context.Context, conf []byte, rc RuntimeConf) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return Result{}, f.fail
	}
	f.adds, f.confs = append(f.adds, rc), append(f.confs, conf)
	if rc.IfName == "lo" {
		return Result{}, nil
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
		f.next++
		a := sub.Addr().As4()
		a[3] = 1 + f.next
		ip = netip.PrefixFrom(netip.AddrFrom4(a), sub.Bits())
	}
	return Result{IP: ip, Gateway: netip.MustParseAddr(r.Gateway), MAC: "02:42:ac:11:00:02"}, nil
}

func (f *fakeCNI) Del(_ context.Context, _ []byte, rc RuntimeConf) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dels = append(f.dels, rc)
	return nil
}

type fakeNS struct {
	mu      sync.Mutex
	created map[string]bool
}

func (f *fakeNS) Create(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.created == nil {
		f.created = map[string]bool{}
	}
	f.created[p] = true
	return nil
}

func (f *fakeNS) Remove(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.created, p)
	return nil
}

func newTestNets(t *testing.T, hostNets ...string) (*Manager, *fakeCNI) {
	t.Helper()
	cni := &fakeCNI{}
	var hp []netip.Prefix
	for _, h := range hostNets {
		hp = append(hp, netip.MustParsePrefix(h))
	}
	m, err := New(Options{Dir: t.TempDir(), NetNSDir: "/run/sax/netns", CNIDir: "/run/sax/cni", CNI: cni, NS: &fakeNS{},
		HostResolvConf: []byte("search lan\nnameserver 127.0.0.53\nnameserver 192.168.64.1\n"),
		HostPrefixes:   func() []netip.Prefix { return hp }, DNSPort: "0", EgressPort: "0",
		Firewall: &fakeFirewall{}, HostAddrs: func() []netip.Prefix { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return m, cni
}

func TestPredefinedAndCreate(t *testing.T) {
	m, _ := newTestNets(t, "172.17.0.0/16") // e.g. a host running Docker
	br, err := m.Get("bridge")
	if err != nil || br.Subnet.String() != "172.18.0.0/16" || br.Gateway.String() != "172.18.0.1" || br.Bridge != "sax0" {
		t.Fatalf("default bridge = %+v %v", br, err)
	}
	if br.DNS() || !br.Managed() || !br.Predefined() {
		t.Fatal("default bridge flags")
	}
	if h, _ := m.Get("host"); h.Driver != DriverHost || h.Managed() {
		t.Fatalf("host = %+v", h)
	}
	n, err := m.Create(network.CreateRequest{Name: "app", Labels: map[string]string{"a": "1"}})
	if err != nil || n.Subnet.String() != "172.19.0.0/16" || n.Bridge != "br-"+n.ID[:12] || !n.DNS() || n.UserSubnet {
		t.Fatalf("app = %+v %v", n, err)
	}
	if got, _ := m.Get(n.ID[:5]); got.Name != "app" {
		t.Fatal("get by prefix")
	}
	cases := []struct {
		req    network.CreateRequest
		status int
	}{
		{network.CreateRequest{Name: "app"}, 409},
		{network.CreateRequest{Name: "bridge"}, 403},
		{network.CreateRequest{}, 400},
		{network.CreateRequest{Name: "-x"}, 400},
		{network.CreateRequest{Name: "o", Driver: "overlay"}, 404},
		{network.CreateRequest{Name: "o", Scope: "swarm"}, 400},
		{network.CreateRequest{Name: "v6", EnableIPv6: ptr(true)}, 400},
		{network.CreateRequest{Name: "over", IPAM: ipam("172.19.5.0/24", "")}, 403},
		{network.CreateRequest{Name: "gw", IPAM: ipam("10.9.0.0/24", "10.8.0.1")}, 400},
		{network.CreateRequest{Name: "six", IPAM: ipam("fd00::/64", "")}, 400},
		{network.CreateRequest{Name: "drv", IPAM: &network.IPAM{Driver: "x", Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.1.0.0/24")}}}}, 404},
	}
	for _, c := range cases {
		if _, err := m.Create(c.req); errs.Status(err) != c.status {
			t.Errorf("create %+v = %v, want %d", c.req, err, c.status)
		}
	}
	u, err := m.Create(network.CreateRequest{Name: "fixed", Internal: true, IPAM: &network.IPAM{Config: []network.IPAMConfig{{
		Subnet: netip.MustParsePrefix("10.9.0.0/24"), IPRange: netip.MustParsePrefix("10.9.0.128/25")}}},
		Options: map[string]string{"com.docker.network.bridge.name": "mybr"}})
	if err != nil || u.Gateway.String() != "10.9.0.1" || !u.UserSubnet || u.Bridge != "mybr" {
		t.Fatalf("fixed = %+v %v", u, err)
	}
	if err := m.Remove(br); errs.Status(err) != 403 {
		t.Fatalf("remove bridge = %v", err)
	}
	var deleted []string
	m.o.DeleteLink = func(name string) error { deleted = append(deleted, name); return nil }
	if err := m.Remove(n); err != nil || len(deleted) != 1 || deleted[0] != n.Bridge {
		t.Fatalf("remove = %v, deleted links %v", err, deleted)
	}
	m.o.DeleteLink = func(string) error { return errors.New("busy") }
	if err := m.Remove(u); err == nil {
		t.Fatal("a failed bridge deletion must fail the removal")
	}
	if _, err := m.Get("fixed"); err != nil {
		t.Fatal("network must stay when its bridge could not be deleted")
	}
	if _, err := m.Get("app"); !errs.IsNotFound(err) {
		t.Fatal("removed network still there")
	}
	// reopening keeps IDs and does not recreate the predefined networks
	m2, err := New(Options{Dir: m.o.Dir, CNI: &fakeCNI{}, NS: &fakeNS{}, HostPrefixes: func() []netip.Prefix { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if b2, _ := m2.Get("bridge"); b2.ID != br.ID || len(m2.List()) != 4 {
		t.Fatalf("reopen: %+v %d", b2, len(m2.List()))
	}
}

func ptr[T any](v T) *T { return &v }

func ipam(subnet, gw string) *network.IPAM {
	c := network.IPAMConfig{Subnet: netip.MustParsePrefix(subnet)}
	if gw != "" {
		c.Gateway = netip.MustParseAddr(gw)
	}
	return &network.IPAM{Config: []network.IPAMConfig{c}}
}

func TestPickSubnetExhausted(t *testing.T) {
	if _, err := pickSubnet([]netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}); errs.Status(err) != 403 {
		t.Fatalf("exhausted = %v", err)
	}
	if lastAddr(netip.MustParsePrefix("10.9.0.128/25")).String() != "10.9.0.255" {
		t.Fatal("lastAddr")
	}
}

func TestConfList(t *testing.T) {
	n := Network{ID: strings.Repeat("a", 64), Bridge: "br-x", Subnet: netip.MustParsePrefix("10.9.0.0/24"),
		Gateway: netip.MustParseAddr("10.9.0.1"), IPRange: netip.MustParsePrefix("10.9.0.128/25")}
	s := string(confList(n, "/run/ipam", false))
	for _, want := range []string{`"bridge":"br-x"`, `"ipMasq":true`, `"rangeStart":"10.9.0.128"`, `"rangeEnd":"10.9.0.254"`,
		`"dst":"0.0.0.0/0"`, `"type":"firewall"`, `"dataDir":"/run/ipam"`, `"ips":true`, `"name":"sax-aaaaaaaaaaaa"`} {
		if !strings.Contains(s, want) {
			t.Errorf("conflist lacks %s: %s", want, s)
		}
	}
	if s := string(confList(n, "/run/ipam", true)); strings.Contains(s, "rangeStart") {
		t.Errorf("a static IP gets the whole subnet: %s", s)
	}
	mid := n
	mid.IPRange = netip.MustParsePrefix("10.9.0.64/26")
	if s := string(confList(mid, "/run/ipam", false)); !strings.Contains(s, `"rangeEnd":"10.9.0.127"`) {
		t.Errorf("a range inside the subnet keeps its last address: %s", s)
	}
	n.Internal = true
	s = string(confList(n, "/run/ipam", false))
	if strings.Contains(s, "firewall") || strings.Contains(s, "0.0.0.0/0") || !strings.Contains(s, `"ipMasq":false`) {
		t.Errorf("internal conflist: %s", s)
	}
}

func TestBridgeOptions(t *testing.T) {
	m, _ := newTestNets(t)
	for _, opts := range []map[string]string{{OptMasquerade: "maybe"}, {OptMTU: "9"}, {OptMTU: "big"}} {
		if _, err := m.Create(network.CreateRequest{Name: "bad", Options: opts}); errs.Status(err) != 400 {
			t.Errorf("create with %v = %v, want 400", opts, err)
		}
	}
	n, err := m.Create(network.CreateRequest{Name: "routed", Options: map[string]string{OptMasquerade: "false", OptMTU: "1420"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(confList(n, "/run/ipam", false))
	if !strings.Contains(s, `"ipMasq":false`) || !strings.Contains(s, `"mtu":1420`) || !strings.Contains(s, `"dst":"0.0.0.0/0"`) {
		t.Errorf("routed conflist: %s", s)
	}
	if n.Options[OptMasquerade] = "true"; !n.Masquerade() || n.MTU() != 1420 {
		t.Error("masquerade on")
	}
}

func TestParseResult(t *testing.T) {
	_, ipn, _ := net.ParseCIDR("10.9.0.7/24")
	ipn.IP = net.ParseIP("10.9.0.7")
	idx := 1
	r := &types100.Result{
		Interfaces: []*types100.Interface{{Name: "br-x", Mac: "aa"}, {Name: "eth0", Mac: "02:42", Sandbox: "/ns"}},
		IPs:        []*types100.IPConfig{{Interface: &idx, Address: *ipn, Gateway: net.ParseIP("10.9.0.1")}},
	}
	got := parseResult(r, "eth0")
	if got.IP.String() != "10.9.0.7/24" || got.Gateway.String() != "10.9.0.1" || got.MAC != "02:42" {
		t.Fatalf("result = %+v", got)
	}
}

func TestSandboxAttach(t *testing.T) {
	m, cni := newTestNets(t)
	ctx := context.Background()
	n, _ := m.Create(network.CreateRequest{Name: "app", IPAM: ipam("10.20.0.0/24", "")})
	if err := m.NewSandbox(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	a, err := m.Attach(ctx, "c1", n, "eth0", netip.MustParseAddr("10.20.0.9"))
	if err != nil || a.IP.String() != "10.20.0.9/24" || a.Gateway.String() != "10.20.0.1" || len(a.EndpointID) != 64 {
		t.Fatalf("attach = %+v %v", a, err)
	}
	if rc := cni.adds[1]; rc.NetNS != "/run/sax/netns/c1" || rc.IfName != "eth0" || cni.adds[0].IfName != "lo" {
		t.Fatalf("cni calls = %+v", cni.adds)
	}
	if err := m.Detach(ctx, "c1", n, "eth0"); err != nil || len(cni.dels) != 1 {
		t.Fatal("detach")
	}
	h, _ := m.Get("host")
	if _, err := m.Attach(ctx, "c1", h, "eth1", netip.Addr{}); errs.Status(err) != 400 {
		t.Fatal("attach to host network")
	}
	cni.fail = errors.New("boom")
	if _, err := m.Attach(ctx, "c1", n, "eth1", netip.Addr{}); err == nil {
		t.Fatal("cni failure")
	}
	if err := m.NewSandbox(ctx, "c2"); err == nil {
		t.Fatal("loopback failure")
	}
	_ = m.RemoveSandbox("c1")
}

func TestResolvConf(t *testing.T) {
	m, _ := newTestNets(t)
	n, _ := m.Create(network.CreateRequest{Name: "app"})
	if s := string(m.ResolvConf(&n)); s != "nameserver "+n.Gateway.String()+"\nsearch lan\noptions ndots:0\n" {
		t.Fatalf("custom = %q", s)
	}
	br, _ := m.Get("bridge")
	if s := string(m.ResolvConf(&br)); s != "nameserver 192.168.64.1\nsearch lan\n" {
		t.Fatalf("bridge = %q", s)
	}
	m.o.HostResolvConf = []byte("nameserver 127.0.0.1\n")
	if s := string(m.ResolvConf(nil)); s != "nameserver 8.8.8.8\nnameserver 8.8.4.4\n" {
		t.Fatalf("fallback = %q", s)
	}
}

// fakeUpstream answers every A query with 9.9.9.9.
func fakeUpstream(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg).SetReply(r)
		resp.Answer = append(resp.Answer, &dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 5}, A: net.ParseIP("9.9.9.9")})
		_ = w.WriteMsg(resp)
	})}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	return pc.LocalAddr().String()
}

func freePort(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	l, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		t.Skip("port busy")
	}
	l.Close()
	_, port, _ := net.SplitHostPort(pc.LocalAddr().String())
	return port
}

func TestDNS(t *testing.T) {
	port := freePort(t)
	d := newDNSServer([]string{"127.0.0.1:1", fakeUpstream(t)}, port)
	d.search = searchDomains([]byte("search Corp.Example. lan\ndomain x.internal\n"))
	var srcMu sync.Mutex
	var gotSrc netip.Addr
	d.setResolver(func(netID string, src netip.Addr, name string) ([]netip.Addr, bool) {
		srcMu.Lock()
		gotSrc = src
		srcMu.Unlock()
		if netID == "n1" && name == "web" {
			return []netip.Addr{netip.MustParseAddr("10.20.0.5")}, true
		}
		return nil, false
	})
	n := Network{ID: "n1", Gateway: netip.MustParseAddr("127.0.0.1")}
	if err := d.ensure(n); err != nil {
		t.Fatal(err)
	}
	if err := d.ensure(n); err != nil {
		t.Fatal("ensure twice")
	}
	defer d.stopAll()
	addr := net.JoinHostPort("127.0.0.1", port)
	ask := func(proto, name string, qt uint16) *dns.Msg {
		t.Helper()
		c := &dns.Client{Net: proto, Timeout: 5 * time.Second}
		resp, _, err := c.Exchange(new(dns.Msg).SetQuestion(dns.Fqdn(name), qt), addr)
		if err != nil {
			t.Fatalf("%s %s: %v", proto, name, err)
		}
		return resp
	}
	if r := ask("udp", "WEB", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "10.20.0.5" || !r.Authoritative {
		t.Fatalf("web = %v", r)
	}
	srcMu.Lock()
	src := gotSrc
	srcMu.Unlock()
	if src.String() != "127.0.0.1" {
		t.Fatalf("source = %s", src)
	}
	if r := ask("udp", "web.corp.example", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].Header().Name != "web.corp.example." {
		t.Fatalf("web with a search suffix = %v", r)
	}
	if r := ask("udp", "web.x.internal", dns.TypeA); len(r.Answer) != 1 {
		t.Fatalf("web with the domain suffix = %v", r)
	}
	if r := ask("tcp", "web", dns.TypeAAAA); len(r.Answer) != 0 || r.Rcode != dns.RcodeSuccess {
		t.Fatalf("AAAA web = %v", r)
	}
	if r := ask("udp", "example.com", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "9.9.9.9" {
		t.Fatalf("forwarded = %v", r)
	}
	d.stop("n1")

	// internal networks do not forward; no upstream at all is SERVFAIL
	in := newDNSServer([]string{fakeUpstream(t)}, port)
	_ = in.ensure(Network{ID: "n2", Gateway: netip.MustParseAddr("127.0.0.1"), Internal: true})
	if r := ask("udp", "example.com", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Fatalf("internal = %v", r)
	}
	in.stopAll()
	none := newDNSServer(nil, port)
	_ = none.ensure(Network{ID: "n3", Gateway: netip.MustParseAddr("127.0.0.1")})
	if r := ask("udp", "example.com", dns.TypeA); r.Rcode != dns.RcodeServerFailure {
		t.Fatalf("no upstream = %v", r)
	}
	none.stopAll()
	if got := Upstreams([]byte("nameserver 127.0.0.53\nnameserver 1.1.1.1\n# x\n")); len(got) != 1 || got[0] != "1.1.1.1:53" {
		t.Fatalf("upstreams = %v", got)
	}
}

func TestAttachLifecycleGuards(t *testing.T) {
	m, cni := newTestNets(t)
	ctx := context.Background()
	n, _ := m.Create(network.CreateRequest{Name: "app"})
	m.o.DeleteLink = func(string) error { return nil }
	cni.fail = errors.New("firewall failed")
	if _, err := m.Attach(ctx, "c1", n, "eth0", netip.Addr{}); err == nil {
		t.Fatal("attach should fail")
	}
	if len(cni.dels) != 1 || cni.dels[0].IfName != "eth0" || m.Members(n.ID) != 0 {
		t.Fatalf("a failed add must be rolled back: dels=%+v members=%d", cni.dels, m.Members(n.ID))
	}
	cni.fail = nil
	if _, err := m.Attach(ctx, "c1", n, "eth0", netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(n); errs.Status(err) != 403 || !strings.Contains(err.Error(), "active endpoints") {
		t.Fatalf("remove with a member = %v", err)
	}
	_ = m.Detach(ctx, "c1", n, "eth0")
	if err := m.Remove(n); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Attach(ctx, "c2", n, "eth0", netip.Addr{}); !errs.IsNotFound(err) {
		t.Fatalf("attach to a removed network = %v", err)
	}
	other, _ := m.Create(network.CreateRequest{Name: "other"})
	m.Adopt([]string{other.ID, other.ID})
	if m.Members(other.ID) != 2 {
		t.Fatal("adopted members not counted")
	}
}

func TestDNSRestartSamePort(t *testing.T) {
	port := freePort(t)
	d := newDNSServer(nil, port)
	n := Network{ID: "n1", Gateway: netip.MustParseAddr("127.0.0.1")}
	for i := 0; i < 3; i++ { // stop right after ensure must free the sockets
		if err := d.ensure(n); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		d.stop("n1")
	}
	d.stop("missing")
}
