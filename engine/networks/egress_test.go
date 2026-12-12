package networks

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
)

func TestCreateEgressValidation(t *testing.T) {
	m, _ := newTestNets(t)
	cases := []struct {
		req  network.CreateRequest
		want string
	}{
		{network.CreateRequest{Name: "open", Options: map[string]string{OptEgressAllow: "example.com"}}, "internal"},
		{network.CreateRequest{Name: "bad", Internal: true, Options: map[string]string{OptEgressAllow: "http://x"}}, "egress rule"},
	}
	for _, c := range cases {
		_, err := m.Create(c.req)
		if errs.Status(err) != 400 || !strings.Contains(err.Error(), c.want) {
			t.Errorf("create %s = %v, want 400 mentioning %q", c.req.Name, err, c.want)
		}
	}
	if _, err := m.Create(network.CreateRequest{Name: "deny-all", Internal: true, Options: map[string]string{OptEgressAllow: ""}}); err != nil {
		t.Fatalf("an empty allow-list (deny all) is valid: %v", err)
	}
}

// connectStatus asks the proxy at addr to CONNECT to target.
func connectStatus(t *testing.T, addr, target string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	line, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line)
}

func TestEgressProxyLifecycle(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	m, _ := newTestNets(t)
	m.egr.logf = func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(f, a...))
	}
	ctx := context.Background()
	// the gateway must be a local address for the proxy to listen on it
	n, err := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("127.0.0.0/24", "127.0.0.1"),
		Options: map[string]string{OptEgressAllow: "127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.EgressAddr(n.ID) != "" {
		t.Fatal("no proxy before a container joins")
	}
	if n.Options[OptEgressPort] != "0" {
		t.Fatalf("the engine records the proxy port: %v", n.Options)
	}
	up, _ := net.Listen("tcp", "127.0.0.1:0")
	defer up.Close()
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	for _, id := range []string{"c1", "c2"} { // the second join reuses the proxy
		if _, err := m.Attach(ctx, id, n, "eth0", netip.Addr{}); err != nil {
			t.Fatal(err)
		}
	}
	addr := m.EgressAddr(n.ID)
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("proxy addr %q", addr)
	}
	fw := m.o.Firewall.(*fakeFirewall)
	_, port, _ := net.SplitHostPort(addr)
	want := SandboxRules{Bridge: n.Bridge, Gateway: n.Gateway, ProxyPort: port, DNSPort: "0"}
	if len(fw.isolated) != 1 || fw.isolated[0] != want {
		t.Fatalf("firewall isolate = %+v, want once %+v", fw.isolated, want)
	}
	if got := connectStatus(t, addr, up.Addr().String()); !strings.HasPrefix(got, "HTTP/1.1 200") {
		t.Fatalf("allowed CONNECT: %q", got)
	}
	if got := connectStatus(t, addr, "example.com:443"); !strings.HasPrefix(got, "HTTP/1.1 403") {
		t.Fatalf("denied CONNECT: %q", got)
	}
	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "network sbx: egress deny CONNECT example.com:443") {
		t.Fatalf("logs: %s", joined)
	}
	for _, id := range []string{"c1", "c2"} {
		_ = m.Detach(ctx, id, n, "eth0")
	}
	m.o.DeleteLink = func(string) error { return nil }
	if err := m.Remove(n); err != nil {
		t.Fatal(err)
	}
	if m.EgressAddr(n.ID) != "" {
		t.Fatal("proxy still registered after remove")
	}
	if _, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		t.Fatal("proxy still listening after remove")
	}
	if len(fw.released) != 1 || fw.released[0] != want {
		t.Fatalf("firewall release = %+v", fw.released)
	}
}

func TestEgressListenFailureFailsAttach(t *testing.T) {
	m, cni := newTestNets(t)
	ctx := context.Background()
	// 10.231.0.1 is not an address of this host: the proxy cannot listen
	n, err := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("10.231.0.0/24", ""),
		Options: map[string]string{OptEgressAllow: "example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Attach(ctx, "c1", n, "eth0", netip.Addr{}); err == nil || !strings.Contains(err.Error(), "egress proxy") {
		t.Fatalf("attach = %v, want an egress proxy error", err)
	}
	if len(cni.dels) != 1 || m.Members(n.ID) != 0 {
		t.Fatalf("a failed attach must undo CNI and membership: dels %d members %d", len(cni.dels), m.Members(n.ID))
	}
	plain, _ := m.Create(network.CreateRequest{Name: "plain", IPAM: ipam("10.232.0.0/24", "")})
	if _, err := m.Attach(ctx, "c2", plain, "eth0", netip.Addr{}); err != nil {
		t.Fatalf("networks without the option get no proxy: %v", err)
	}
}

func TestEgressAdoptAndClose(t *testing.T) {
	m, _ := newTestNets(t)
	var logged []string
	m.o.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	ok, _ := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("127.0.0.0/24", "127.0.0.1"),
		Options: map[string]string{OptEgressAllow: ""}})
	bad, _ := m.Create(network.CreateRequest{Name: "far", Internal: true, IPAM: ipam("10.233.0.0/24", ""),
		Options: map[string]string{OptEgressAllow: ""}})
	m.Adopt([]string{ok.ID, bad.ID})
	if m.EgressAddr(ok.ID) == "" {
		t.Fatal("adopt must serve the proxy")
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "adopt network far") {
		t.Fatalf("logs %v", logged)
	}
	addr := m.EgressAddr(ok.ID)
	m.Close()
	if m.EgressAddr(ok.ID) != "" {
		t.Fatal("close must stop proxies")
	}
	if fw := m.o.Firewall.(*fakeFirewall); len(fw.released) != 0 {
		t.Fatal("closing the engine keeps the firewall: containers outlive it")
	}
	if _, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		t.Fatal("still listening after close")
	}
}

func TestEgressEnsureBadStoredPolicy(t *testing.T) {
	e := newEgressServers("0", "53", &fakeFirewall{}, func() []netip.Prefix { return nil }, nil)
	n := Network{ID: "x", Name: "x", Gateway: netip.MustParseAddr("127.0.0.1"), Options: map[string]string{OptEgressAllow: "http://bad"}}
	if err := e.ensure(n); err == nil {
		t.Fatal("a stored bad policy must not serve")
	}
}

type fakeFirewall struct {
	mu                 sync.Mutex
	isolated, released []SandboxRules
	fail               error
}

func (f *fakeFirewall) Isolate(r SandboxRules) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.isolated = append(f.isolated, r)
	return nil
}

func (f *fakeFirewall) Release(r SandboxRules) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, r)
	return f.fail
}

func TestEgressFirewallFailureFailsAttach(t *testing.T) {
	m, cni := newTestNets(t)
	m.o.Firewall.(*fakeFirewall).fail = errors.New("no iptables")
	n, _ := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("127.0.0.0/24", "127.0.0.1"),
		Options: map[string]string{OptEgressAllow: ""}})
	if _, err := m.Attach(context.Background(), "c1", n, "eth0", netip.Addr{}); err == nil || !strings.Contains(err.Error(), "no iptables") {
		t.Fatalf("attach = %v", err)
	}
	if m.EgressAddr(n.ID) != "" || len(cni.dels) != 1 {
		t.Fatal("no proxy and no interface without the firewall")
	}
}

func TestEgressPortInUse(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	_, port, _ := net.SplitHostPort(taken.Addr().String())
	e := newEgressServers(port, "53", &fakeFirewall{}, func() []netip.Prefix { return nil }, nil)
	n := Network{ID: "x", Name: "x", Gateway: netip.MustParseAddr("127.0.0.1"), Options: map[string]string{OptEgressAllow: ""}}
	if err := e.ensure(n); err == nil || !strings.Contains(err.Error(), "--egress-port") {
		t.Fatalf("ensure = %v", err)
	}
}

func TestEgressReleaseWithoutProxy(t *testing.T) {
	m, _ := newTestNets(t)
	n, _ := m.Create(network.CreateRequest{Name: "sbx", Internal: true, IPAM: ipam("10.240.0.0/24", ""),
		Options: map[string]string{OptEgressAllow: ""}})
	m.o.DeleteLink = func(string) error { return nil }
	fw := m.o.Firewall.(*fakeFirewall)
	fw.fail = errors.New("busy")
	var logged []string
	m.o.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	if err := m.Remove(n); err != nil {
		t.Fatalf("a firewall error is logged, not fatal: %v", err)
	}
	want := SandboxRules{Bridge: n.Bridge, Gateway: n.Gateway, ProxyPort: "0", DNSPort: "0"}
	if len(fw.released) != 1 || fw.released[0] != want || len(logged) != 1 {
		t.Fatalf("released %+v logs %v", fw.released, logged)
	}
	plain, _ := m.Create(network.CreateRequest{Name: "plain", IPAM: ipam("10.241.0.0/24", "")})
	if err := m.egr.release(plain); err != nil || len(fw.released) != 1 {
		t.Fatal("plain networks have no firewall")
	}
}
